package codex

import (
	"testing"
)

func TestSelectDefaultCodexModel(t *testing.T) {
	models := []string{
		"text-embedding-3-large",
		"gpt-4o",
		"gpt-5-mini",
		"gpt-5.4-codex",
		"gpt-5-codex",
		"whisper-1",
	}
	if got := SelectDefaultCodexModel(models); got != "gpt-5.4-codex" {
		t.Fatalf("got %q, want gpt-5.4-codex", got)
	}

	if got := SelectDefaultCodexModel([]string{"text-embedding-3-small", "dall-e-3"}); got != "" {
		t.Fatalf("expected empty for non-coding models, got %q", got)
	}
	if got := SelectDefaultCodexModel([]string{"gpt-4.1", "gpt-5.2"}); got != "gpt-5.2" {
		t.Fatalf("got %q, want gpt-5.2", got)
	}
	if got := SelectDefaultCodexModel([]string{"o3-mini", "gpt-5-codex-mini", "gpt-5-codex"}); got != "gpt-5-codex" {
		t.Fatalf("got %q, want gpt-5-codex", got)
	}
	if got := SelectDefaultCodexModel([]string{"gpt-5.3-codex", "gpt-5.4-codex", "gpt-5.4", "gpt-5.4-mini"}); got != "gpt-5.4" {
		t.Fatalf("got %q, want gpt-5.4", got)
	}
}

func TestCodexModelTierVendorPrefixAndThirdPartyRanking(t *testing.T) {
	// Vendor-prefixed OpenAI flagship beats codex aliases and lightweight gpt-6-luna.
	if got := SelectDefaultCodexModel([]string{"gpt-6-luna", "gpt-5.4-codex", "openai/gpt-6.3-astra"}); got != "openai/gpt-6.3-astra" {
		t.Fatalf("got %q, want openai/gpt-6.3-astra", got)
	}
	// Lightweight GPT-6 variants (gpt-6-luna, gpt-6.2-mini) must not outrank full gpt-5.4/codex flagships,
	// while still beating third-party models on mixed relays.
	if got := SelectDefaultCodexModel([]string{"gpt-6-luna", "gpt-6.2-mini", "gpt-5.4"}); got != "gpt-5.4" {
		t.Fatalf("got %q, want gpt-5.4", got)
	}
	if got := SelectDefaultCodexModel([]string{"deepseek/deepseek-v4-pro", "gpt-6-luna"}); got != "gpt-6-luna" {
		t.Fatalf("got %q, want gpt-6-luna", got)
	}
	if got := SelectDefaultCodexModel([]string{"deepseek/deepseek-v4-pro", "gpt-6.2-mini"}); got != "gpt-6.2-mini" {
		t.Fatalf("got %q, want gpt-6.2-mini", got)
	}
	// Lightweight Codex slugs (including vendor-prefixed luna/nano) must not outrank full Codex models.
	if got := SelectDefaultCodexModel([]string{"gpt-6-luna-codex", "openai/codex-gpt-6-luna", "gpt-5.4-codex"}); got != "gpt-5.4-codex" {
		t.Fatalf("got %q, want gpt-5.4-codex", got)
	}
	// Dated snapshots (YYYY-MM-DD) and Azure gpt-35 slugs must never leak month/day or 35 into GPT-5+/6 tiers.
	if got := SelectDefaultCodexModel([]string{"gpt-4o-2024-11-20", "gpt-4o-mini-2024-07-18", "gpt-35-turbo", "gpt-6.2-sol"}); got != "gpt-6.2-sol" {
		t.Fatalf("got %q, want gpt-6.2-sol", got)
	}
	if got := SelectDefaultCodexModel([]string{"gpt-4o-mini-2024-07-18", "deepseek/deepseek-v4-pro"}); got != "deepseek/deepseek-v4-pro" {
		t.Fatalf("got %q, want deepseek/deepseek-v4-pro", got)
	}
	if got := SelectDefaultCodexModel([]string{"gpt-5-2025-08-07", "gpt-5.4"}); got != "gpt-5.4" {
		t.Fatalf("got %q, want gpt-5.4", got)
	}
	if got := SelectDefaultCodexModel([]string{"gpt-5-codex-2025-09-01", "gpt-5.4-codex"}); got != "gpt-5.4-codex" {
		t.Fatalf("got %q, want gpt-5.4-codex", got)
	}
	// gpt-5-mini (tier 25) must stay above third-party models (tier 24) on mixed relays.
	if got := SelectDefaultCodexModel([]string{"deepseek/deepseek-v4-pro", "gpt-5-mini", "claude-sonnet-4-5"}); got != "gpt-5-mini" {
		t.Fatalf("got %q, want gpt-5-mini", got)
	}
	// Pure third-party relay: flagship coding models (tier 24) beat lightweight variants (22) and o3/gpt-4o (20/15).
	ranked := RankCodexModels([]string{"gpt-4o", "o3", "deepseek-lite", "deepseek/deepseek-v4-pro", "qwen3-coder"})
	if len(ranked) != 5 || ranked[0] != "deepseek/deepseek-v4-pro" {
		t.Fatalf("unexpected ranking: %v", ranked)
	}
	if ranked[len(ranked)-1] != "gpt-4o" {
		t.Fatalf("expected gpt-4o last, got %v", ranked)
	}
}
