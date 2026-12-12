package codex

import (
	"encoding/json"
	"fmt"
	"strings"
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
	// Vendor-prefixed OpenAI flagship beats codex aliases.
	if got := SelectDefaultCodexModel([]string{"gpt-5.4-codex", "openai/gpt-6.3-astra"}); got != "openai/gpt-6.3-astra" {
		t.Fatalf("got %q, want openai/gpt-6.3-astra", got)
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

func TestBuildCodexModelCatalogJSON(t *testing.T) {
	if raw, err := BuildCodexModelCatalogJSON(nil, "gpt-5.4"); err != nil || raw != nil {
		t.Fatalf("expected (nil, nil) for empty models, got (%v, %v)", string(raw), err)
	}

	// Feed > MaxCodexCatalogModels entries plus diverse families.
	input := []string{
		"openai/gpt-5.4",
		"gpt-7",
		"o3",
		"claude-sonnet-4-5",
		"kimi-k2-0905",
		"qwen3-coder",
		"qwen3-codex",
		"deepseek/deepseek-v4-pro",
		"deepseek-chat",
		"gpt-4o",
		"unknown-custom-llm",
		"text-embedding-3-large",
	}
	for i := 0; i < 30; i++ {
		input = append(input, fmt.Sprintf("extra-model-%02d", i))
	}

	raw, err := BuildCodexModelCatalogJSON(input, "deepseek-chat")
	if err != nil {
		t.Fatalf("BuildCodexModelCatalogJSON: %v", err)
	}
	var parsed struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal catalog: %v", err)
	}
	if len(parsed.Models) != MaxCodexCatalogModels {
		t.Fatalf("len(models) = %d, want %d", len(parsed.Models), MaxCodexCatalogModels)
	}
	if parsed.Models[0]["slug"] != "deepseek-chat" || parsed.Models[0]["priority"] != float64(0) {
		t.Fatalf("selectedModel not pinned at priority 0: %+v", parsed.Models[0])
	}

	bySlug := make(map[string]map[string]any, len(parsed.Models))
	for _, m := range parsed.Models {
		slug, _ := m["slug"].(string)
		bySlug[slug] = m
		// No deprecated duplicate top-level base_instructions.
		if _, hasLegacy := m["base_instructions"]; hasLegacy {
			t.Fatalf("model %s must not emit deprecated top-level base_instructions", slug)
		}
		msgs, _ := m["model_messages"].(map[string]any)
		if instr, _ := msgs["instructions_template"].(string); strings.TrimSpace(instr) == "" {
			t.Fatalf("model %s missing instructions_template", slug)
		}
		if m["default_reasoning_summary"] != "none" {
			t.Fatalf("model %s default_reasoning_summary = %v, want none", slug, m["default_reasoning_summary"])
		}
		if m["supports_search_tool"] != false {
			t.Fatalf("model %s supports_search_tool = %v, want false", slug, m["supports_search_tool"])
		}
	}

	// OpenAI GPT-5+ family (including future gpt-7): 272K + freeform + adapted prompt.
	for _, slug := range []string{"openai/gpt-5.4", "gpt-7"} {
		gpt := bySlug[slug]
		if gpt == nil {
			t.Fatalf("missing %s", slug)
		}
		if gpt["context_window"] != float64(272000) || gpt["apply_patch_tool_type"] != "freeform" {
			t.Fatalf("%s metadata mismatch: ctx=%v patch=%v", slug, gpt["context_window"], gpt["apply_patch_tool_type"])
		}
		gptInstr := gpt["model_messages"].(map[string]any)["instructions_template"].(string)
		if strings.Contains(gptInstr, `{"command":["apply_patch"`) {
			t.Fatalf("freeform %s prompt should not retain shell JSON apply_patch snippet", slug)
		}
		if lvls, _ := gpt["supported_reasoning_levels"].([]any); len(lvls) != 4 {
			t.Fatalf("%s reasoning levels = %d, want 4", slug, len(lvls))
		}
	}

	// o3: 200K + apply_patch_tool_type nil.
	o3 := bySlug["o3"]
	if o3 == nil || o3["context_window"] != float64(200000) || o3["apply_patch_tool_type"] != nil {
		t.Fatalf("o3 metadata mismatch: %+v", o3)
	}

	// Claude / Kimi K2: 200K + apply_patch_tool_type nil + 3 reasoning levels.
	for _, slug := range []string{"claude-sonnet-4-5", "kimi-k2-0905"} {
		m := bySlug[slug]
		if m == nil || m["context_window"] != float64(200000) || m["apply_patch_tool_type"] != nil {
			t.Fatalf("%s metadata mismatch: %+v", slug, m)
		}
		if lvls, _ := m["supported_reasoning_levels"].([]any); len(lvls) != 3 {
			t.Fatalf("%s reasoning levels = %d, want 3", slug, len(lvls))
		}
	}

	// Qwen (including third-party qwen3-codex alias) / DeepSeek-v4: 128K + apply_patch_tool_type nil (never freeform).
	for _, slug := range []string{"qwen3-coder", "qwen3-codex", "deepseek/deepseek-v4-pro"} {
		m := bySlug[slug]
		if m == nil || m["context_window"] != float64(128000) || m["apply_patch_tool_type"] != nil {
			t.Fatalf("%s metadata mismatch: %+v", slug, m)
		}
	}

	// DeepSeek-chat: conservative 64K + shell prompt intact.
	ds := bySlug["deepseek-chat"]
	if ds == nil || ds["context_window"] != float64(64000) || ds["apply_patch_tool_type"] != nil {
		t.Fatalf("deepseek-chat metadata mismatch: %+v", ds)
	}
	dsInstr := ds["model_messages"].(map[string]any)["instructions_template"].(string)
	if !strings.Contains(dsInstr, `{"command":["apply_patch"`) {
		t.Fatal("shell-mode deepseek-chat prompt should retain apply_patch command format")
	}

	// gpt-4o: 128K + non-reasoning ([] and null default).
	g4o := bySlug["gpt-4o"]
	if g4o == nil || g4o["context_window"] != float64(128000) || g4o["default_reasoning_level"] != nil {
		t.Fatalf("gpt-4o metadata mismatch: %+v", g4o)
	}
	if lvls, ok := g4o["supported_reasoning_levels"].([]any); !ok || len(lvls) != 0 {
		t.Fatalf("gpt-4o supported_reasoning_levels should be empty array [], got %#v", g4o["supported_reasoning_levels"])
	}
}
