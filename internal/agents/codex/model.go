package codex

import (
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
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
		strings.Contains(name, "haiku") ||
		strings.Contains(name, "luna")
}

func isOpenAICodexSlug(name string) bool {
	return strings.HasPrefix(name, "codex-") || (strings.HasPrefix(name, "gpt-") && strings.Contains(name, "codex"))
}

func isLegacyGPT3Or4Slug(name string) bool {
	return strings.HasPrefix(name, "gpt-4") || strings.HasPrefix(name, "gpt-3")
}

func codexModelTier(lower string, major, minor, _ int) int {
	name := stripModelVendorPrefix(lower)
	switch {
	case strings.HasPrefix(name, "gpt-") && !isLegacyGPT3Or4Slug(name) && !strings.Contains(name, "codex") && !isLightweightModelVariant(name) && (major > 5 || (major == 5 && minor >= 4)):
		// From gpt-5.4 onward, OpenAI unified Codex onto the flagship gpt-5.4+/gpt-6.x slugs;
		// prefer them over third-party *-codex aliases that lack built-in Codex CLI metadata.
		return 45
	case isOpenAICodexSlug(name) && !isLightweightModelVariant(name):
		return 40
	case isOpenAICodexSlug(name):
		return 35
	case strings.HasPrefix(name, "gpt-5") && !isLightweightModelVariant(name):
		return 30
	case strings.HasPrefix(name, "gpt-") && !isLegacyGPT3Or4Slug(name) && major >= 5:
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
