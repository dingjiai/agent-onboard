package agent

import (
	"path/filepath"
	"testing"
)

func TestRegistryFindByCompanionID(t *testing.T) {
	codex := &stubAdapter{meta: Meta{
		ID:          "codex",
		DisplayName: "Codex CLI",
		Companion: &CompanionMeta{
			ID:          "codex-app",
			Name:        "Codex App",
			DisplayName: "Codex App（桌面端）",
		},
	}}
	claude := &stubAdapter{meta: Meta{
		ID:          "claude",
		DisplayName: "Claude Code",
	}}

	reg := NewRegistry(codex, claude)
	got, ok := reg.FindByCompanionID(" CODEX-APP ")
	if !ok || got != codex {
		t.Fatalf("FindByCompanionID(codex-app) = (%v, %v), want codex", got, ok)
	}
	if got, ok := reg.FindByCompanionID("unknown"); ok || got != nil {
		t.Fatalf("FindByCompanionID(unknown) = (%v, %v), want (nil, false)", got, ok)
	}
	if got, ok := reg.FindByCompanionID(""); ok || got != nil {
		t.Fatalf("FindByCompanionID(empty) = (%v, %v), want (nil, false)", got, ok)
	}
	var nilReg *Registry
	if got, ok := nilReg.FindByCompanionID("codex-app"); ok || got != nil {
		t.Fatalf("nilReg.FindByCompanionID = (%v, %v), want (nil, false)", got, ok)
	}
}

func TestManagedInstallDirAndResolveConfigHome(t *testing.T) {
	if got := ManagedInstallDir("   ", "agents/codex/npm"); got != "" {
		t.Fatalf("ManagedInstallDir blank = %q, want empty", got)
	}
	appHome := t.TempDir()
	want := filepath.Join(appHome, "agents", "codex", "npm")
	if got := ManagedInstallDir(appHome, "agents/codex/npm"); got != want {
		t.Fatalf("ManagedInstallDir = %q, want %q", got, want)
	}

	override := filepath.Join(t.TempDir(), "custom")
	got, err := ResolveConfigHome(RuntimeDeps{ConfigHomeOverride: " " + override + " "}, func() (string, error) {
		t.Fatal("defaultFn should not be called when override is set")
		return "", nil
	})
	if err != nil || got != filepath.Clean(override) {
		t.Fatalf("ResolveConfigHome override = (%q, %v), want %q", got, err, override)
	}

	fallbackDir := filepath.Join(t.TempDir(), "default")
	got, err = ResolveConfigHome(RuntimeDeps{}, func() (string, error) {
		return fallbackDir, nil
	})
	if err != nil || got != fallbackDir {
		t.Fatalf("ResolveConfigHome default = (%q, %v), want %q", got, err, fallbackDir)
	}
}

func TestModelVersionAndRanking(t *testing.T) {
	cases := []struct {
		id                 string
		major, minor, date int
	}{
		{"gpt-5.4-codex", 5, 4, 0},
		{"gpt-5-codex", 5, 0, 0},
		{"o4-mini", 4, 0, 0},
		{"gpt-4o", 0, 0, 0},
		{"claude-3-7-sonnet-20250219", 3, 7, 20250219},
		{"claude-sonnet-4-5-20250929", 4, 5, 20250929},
		{"claude-3-5-sonnet-latest", 3, 5, 99999999},
		{"anthropic/claude-4.6-sonnet", 4, 6, 0},
	}
	for _, tc := range cases {
		maj, min, dt := ParseModelVersion(tc.id)
		if maj != tc.major || min != tc.minor || dt != tc.date {
			t.Errorf("ParseModelVersion(%q) = (%d,%d,%d), want (%d,%d,%d)",
				tc.id, maj, min, dt, tc.major, tc.minor, tc.date)
		}
	}

	if !IsNonCodingModel("text-embedding-3-large") || !IsNonCodingModel("whisper-1") || IsNonCodingModel("gpt-5.4") {
		t.Fatalf("unexpected IsNonCodingModel result")
	}

	ranked := RankModels(
		[]string{"", "text-embedding-3-large", "m-4.1", "m-4.2", "m-4.2", "m-5.0-20250101", "m-5.0-latest"},
		func(_ string, _, _, _ int) int { return 10 },
	)
	want := []string{"m-5.0-latest", "m-5.0-20250101", "m-4.2", "m-4.1"}
	if len(ranked) != len(want) {
		t.Fatalf("RankModels len = %d (%v), want %v", len(ranked), ranked, want)
	}
	for i := range want {
		if ranked[i] != want[i] {
			t.Fatalf("RankModels[%d] = %q, want %q (all=%v)", i, ranked[i], want[i], ranked)
		}
	}

	// Regression: qwen3-coder must outrank qwen-2.5-coder via unicode.IsLetter prefix stripping.
	qwenRanked := RankModels(
		[]string{"qwen-2.5-coder", "qwen3-coder"},
		func(_ string, _, _, _ int) int { return 10 },
	)
	if len(qwenRanked) != 2 || qwenRanked[0] != "qwen3-coder" {
		t.Fatalf("expected qwen3-coder before qwen-2.5-coder, got %v", qwenRanked)
	}
}
