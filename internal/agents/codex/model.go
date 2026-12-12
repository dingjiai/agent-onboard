package codex

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
)

// Upstream source: openai/codex (Apache-2.0)
// File: codex-rs/models-manager/prompt.md
// Pinned commit: 2cf2a6a844f1fc2ddd489c8a67fa8bc2f59a6f3d
//
//go:embed codex_prompt.md
var codexBaseInstructions string

// MaxCodexCatalogModels caps the number of models written to onboard-models.json
// to keep catalog size bounded while preserving the selected model at priority 0.
const MaxCodexCatalogModels = 25

const (
	shellApplyPatchLine    = "- Use the `apply_patch` tool to edit files (NEVER try `applypatch` or `apply-patch`, only `apply_patch`): {\"command\":[\"apply_patch\",\"*** Begin Patch\\\\n*** Update File: path/to/file.py\\\\n@@ def example():\\\\n- pass\\\\n+ return 123\\\\n*** End Patch\"]}"
	freeformApplyPatchLine = "- Use the `apply_patch` tool directly to edit files (NEVER try `applypatch` or `apply-patch`, only `apply_patch`)."
)

// SelectDefaultCodexModel picks the best default model for Codex CLI.
// Priority: unified flagship gpt-5.4+ > *-codex (newer version first) > gpt-5* > third-party coding > o3*/o4* > other coding/chat models.
// Non-coding models (embeddings, whisper, tts, dall-e, moderation, audio, image, video) are excluded.
func SelectDefaultCodexModel(models []string) string {
	return agent.SelectBestModel(models, codexModelTier)
}

// RankCodexModels returns valid Codex / OpenAI coding models sorted from best to least preferred.
func RankCodexModels(models []string) []string {
	return agent.RankModels(models, codexModelTier)
}

func stripModelVendorPrefix(lower string) string {
	if idx := strings.LastIndex(lower, "/"); idx >= 0 {
		return lower[idx+1:]
	}
	return lower
}

func isThirdPartyCodingModel(name string) bool {
	return strings.HasPrefix(name, "deepseek-") ||
		strings.HasPrefix(name, "claude-") ||
		strings.HasPrefix(name, "qwen") ||
		strings.HasPrefix(name, "qwq") ||
		strings.HasPrefix(name, "kimi-") ||
		strings.HasPrefix(name, "glm-")
}

func isLightweightModelVariant(name string) bool {
	return strings.Contains(name, "mini") ||
		strings.Contains(name, "nano") ||
		strings.Contains(name, "lite") ||
		strings.Contains(name, "haiku")
}

func isOpenAICodexSlug(name string) bool {
	return strings.HasPrefix(name, "codex-") || (strings.HasPrefix(name, "gpt-") && strings.Contains(name, "codex"))
}

func codexModelTier(lower string, major, minor, _ int) int {
	name := stripModelVendorPrefix(lower)
	switch {
	case strings.HasPrefix(name, "gpt-") && !strings.Contains(name, "codex") && !strings.Contains(name, "mini") && !strings.Contains(name, "nano") && (major > 5 || (major == 5 && minor >= 4)):
		// From gpt-5.4 onward, OpenAI unified Codex onto the flagship gpt-5.4+ slug;
		// prefer it over third-party *-codex aliases that lack built-in Codex CLI metadata.
		return 45
	case isOpenAICodexSlug(name) && !strings.Contains(name, "mini"):
		return 40
	case isOpenAICodexSlug(name):
		return 35
	case strings.HasPrefix(name, "gpt-5") && !strings.Contains(name, "mini") && !strings.Contains(name, "nano"):
		return 30
	case strings.HasPrefix(name, "gpt-5"):
		return 25
	case isThirdPartyCodingModel(name) && !isLightweightModelVariant(name):
		return 24
	case isThirdPartyCodingModel(name):
		return 22
	case strings.HasPrefix(name, "o4") || strings.HasPrefix(name, "o3"):
		return 20
	case strings.HasPrefix(name, "gpt-4.1") || strings.HasPrefix(name, "gpt-4o"):
		return 15
	default:
		return 10
	}
}

type codexModelsResponse struct {
	Models []codexModelInfo `json:"models"`
}

type codexReasoningEffort struct {
	Effort      string `json:"effort"`
	Description string `json:"description"`
}

type codexTruncationPolicy struct {
	Mode  string `json:"mode"`
	Limit int    `json:"limit"`
}

type codexModelMessages struct {
	InstructionsTemplate string `json:"instructions_template"`
}

type codexModelInfo struct {
	Slug                              string                 `json:"slug"`
	DisplayName                       string                 `json:"display_name"`
	Description                       *string                `json:"description"`
	DefaultReasoningLevel             *string                `json:"default_reasoning_level"`
	SupportedReasoningLevels          []codexReasoningEffort `json:"supported_reasoning_levels"`
	ShellType                         string                 `json:"shell_type"`
	Visibility                        string                 `json:"visibility"`
	SupportedInAPI                    bool                   `json:"supported_in_api"`
	Priority                          int                    `json:"priority"`
	AvailabilityNux                   any                    `json:"availability_nux"`
	Upgrade                           any                    `json:"upgrade"`
	SupportsReasoningSummaryParameter bool                   `json:"supports_reasoning_summary_parameter"`
	DefaultReasoningSummary           string                 `json:"default_reasoning_summary"`
	SupportVerbosity                  bool                   `json:"support_verbosity"`
	DefaultVerbosity                  any                    `json:"default_verbosity"`
	ApplyPatchToolType                *string                `json:"apply_patch_tool_type"`
	WebSearchToolType                 string                 `json:"web_search_tool_type"`
	TruncationPolicy                  codexTruncationPolicy  `json:"truncation_policy"`
	ContextWindow                     int                    `json:"context_window"`
	MaxContextWindow                  int                    `json:"max_context_window"`
	EffectiveContextWindowPercent     int                    `json:"effective_context_window_percent"`
	ExperimentalSupportedTools        []string               `json:"experimental_supported_tools"`
	InputModalities                   []string               `json:"input_modalities"`
	SupportsSearchTool                bool                   `json:"supports_search_tool"`
	ModelMessages                     codexModelMessages     `json:"model_messages"`
}

var (
	reasoningLevels4 = []codexReasoningEffort{
		{Effort: "low", Description: "Fast responses with lighter reasoning"},
		{Effort: "medium", Description: "Balanced speed and reasoning depth"},
		{Effort: "high", Description: "Greater reasoning depth for complex problems"},
		{Effort: "xhigh", Description: "Extra high reasoning depth for complex problems"},
	}
	reasoningLevels3 = []codexReasoningEffort{
		{Effort: "low", Description: "Fast responses with lighter reasoning"},
		{Effort: "medium", Description: "Balanced speed and reasoning depth"},
		{Effort: "high", Description: "Greater reasoning depth for complex problems"},
	}
)

func strPtr(s string) *string { return &s }

func codexFreeformInstructions() string {
	return strings.Replace(codexBaseInstructions, shellApplyPatchLine, freeformApplyPatchLine, 1)
}

func buildCodexModelEntry(slug string, priority int, shellInstr, freeformInstr string) codexModelInfo {
	name := stripModelVendorPrefix(strings.ToLower(slug))
	major, _, _ := agent.ParseModelVersion(name)

	isOpenAIGPT5PlusOrCodex := (strings.HasPrefix(name, "gpt-") && major >= 5) || isOpenAICodexSlug(name)
	isOpenAIOSeries := strings.HasPrefix(name, "o3") || strings.HasPrefix(name, "o4")

	var (
		ctxWindow       int
		applyPatchType  *string
		defaultLevel    *string
		supportedLevels []codexReasoningEffort
		instr           = shellInstr
	)

	switch {
	case isOpenAIGPT5PlusOrCodex:
		ctxWindow = 272000
		applyPatchType = strPtr("freeform")
		defaultLevel = strPtr("medium")
		supportedLevels = reasoningLevels4
		instr = freeformInstr
	case isOpenAIOSeries:
		ctxWindow = 200000
		applyPatchType = nil
		defaultLevel = strPtr("medium")
		supportedLevels = reasoningLevels4
	default:
		applyPatchType = nil
		switch {
		case strings.HasPrefix(name, "claude-"), strings.HasPrefix(name, "kimi-k2"):
			ctxWindow = 200000
		case strings.HasPrefix(name, "qwen"), strings.HasPrefix(name, "qwq"),
			strings.HasPrefix(name, "glm-"),
			strings.HasPrefix(name, "gpt-4.1"), strings.HasPrefix(name, "gpt-4o"),
			strings.HasPrefix(name, "deepseek-v4"), strings.HasPrefix(name, "deepseek-flash"):
			ctxWindow = 128000
		default:
			ctxWindow = 64000
		}
		if isThirdPartyCodingModel(name) {
			defaultLevel = strPtr("medium")
			supportedLevels = reasoningLevels3
		} else {
			defaultLevel = nil
			supportedLevels = []codexReasoningEffort{}
		}
	}

	return codexModelInfo{
		Slug:                              slug,
		DisplayName:                       slug,
		Description:                       strPtr("Custom provider model " + slug),
		DefaultReasoningLevel:             defaultLevel,
		SupportedReasoningLevels:          supportedLevels,
		ShellType:                         "shell_command",
		Visibility:                        "list",
		SupportedInAPI:                    true,
		Priority:                          priority,
		AvailabilityNux:                   nil,
		Upgrade:                           nil,
		SupportsReasoningSummaryParameter: false,
		DefaultReasoningSummary:           "none",
		SupportVerbosity:                  false,
		DefaultVerbosity:                  nil,
		ApplyPatchToolType:                applyPatchType,
		WebSearchToolType:                 "text",
		TruncationPolicy:                  codexTruncationPolicy{Mode: "bytes", Limit: 10000},
		ContextWindow:                     ctxWindow,
		MaxContextWindow:                  ctxWindow,
		EffectiveContextWindowPercent:     95,
		ExperimentalSupportedTools:        []string{},
		InputModalities:                   []string{"text", "image"},
		SupportsSearchTool:                false,
		ModelMessages:                     codexModelMessages{InstructionsTemplate: instr},
	}
}

// BuildCodexModelCatalogJSON builds a Codex CLI model_catalog_json payload from candidate
// provider models, ranking and capping to MaxCodexCatalogModels with selectedModel pinned at priority 0.
// Returns (nil, nil) when no valid models remain.
func BuildCodexModelCatalogJSON(models []string, selectedModel string) ([]byte, error) {
	if len(models) == 0 {
		return nil, nil
	}
	baseInstr := strings.TrimSpace(codexBaseInstructions)
	if baseInstr == "" {
		return nil, errors.New("embedded codex_prompt.md is empty")
	}

	ranked := RankCodexModels(models)
	sel := strings.TrimSpace(selectedModel)
	if sel != "" {
		ordered := make([]string, 0, len(ranked)+1)
		ordered = append(ordered, sel)
		for _, m := range ranked {
			if m != sel {
				ordered = append(ordered, m)
			}
		}
		ranked = ordered
	}
	if len(ranked) == 0 {
		return nil, nil
	}
	if len(ranked) > MaxCodexCatalogModels {
		ranked = ranked[:MaxCodexCatalogModels]
	}

	freeformInstr := strings.TrimSpace(codexFreeformInstructions())
	entries := make([]codexModelInfo, len(ranked))
	for i, slug := range ranked {
		entries[i] = buildCodexModelEntry(slug, i, baseInstr, freeformInstr)
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(codexModelsResponse{Models: entries}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
