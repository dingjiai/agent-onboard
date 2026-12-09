package codex

import (
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
)

// SelectDefaultCodexModel picks the best default model for Codex CLI.
// Priority: unified flagship gpt-5.4+ > *-codex (newer version first) > gpt-5* > o3*/o4* > other coding/chat models.
// Non-coding models (embeddings, whisper, tts, dall-e, moderation, audio, image, video) are excluded.
func SelectDefaultCodexModel(models []string) string {
	return agent.SelectBestModel(models, codexModelTier)
}

// RankCodexModels returns valid Codex / OpenAI coding models sorted from best to least preferred.
func RankCodexModels(models []string) []string {
	return agent.RankModels(models, codexModelTier)
}

func codexModelTier(lower string, major, minor, _ int) int {
	switch {
	case strings.HasPrefix(lower, "gpt-") && !strings.Contains(lower, "codex") && !strings.Contains(lower, "mini") && !strings.Contains(lower, "nano") && (major > 5 || (major == 5 && minor >= 4)):
		// From gpt-5.4 onward, OpenAI unified Codex onto the flagship gpt-5.4+ slug;
		// prefer it over third-party *-codex aliases that lack built-in Codex CLI metadata.
		return 45
	case strings.Contains(lower, "codex") && !strings.Contains(lower, "mini"):
		return 40
	case strings.Contains(lower, "codex"):
		return 35
	case strings.HasPrefix(lower, "gpt-5") && !strings.Contains(lower, "mini") && !strings.Contains(lower, "nano"):
		return 30
	case strings.HasPrefix(lower, "gpt-5"):
		return 25
	case strings.HasPrefix(lower, "o4") || strings.HasPrefix(lower, "o3"):
		return 20
	case strings.HasPrefix(lower, "gpt-4.1") || strings.HasPrefix(lower, "gpt-4o"):
		return 15
	default:
		return 10
	}
}
