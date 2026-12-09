package claude

import (
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
)

// SelectDefaultClaudeModel chooses the best coding model from a list of model IDs:
//  1. Native/relay Claude non-Haiku models: claude-sonnet-4+/5+ > claude-opus-4+/5+ > claude-3-7-sonnet > claude-3-5-sonnet > other claude-*
//  2. Domestic Anthropic-compatible coding models (when no claude-* exists):
//     glm-5/glm-4 > deepseek-chat/v3/coder > kimi-k2/moonshot > qwen3-coder/qwen-coder/qwen-max > minimax > other non-OpenAI chat models.
func SelectDefaultClaudeModel(models []string) string {
	return agent.SelectBestModel(models, claudeModelTier)
}

// RankClaudeModels returns valid Claude / Anthropic-compatible coding models sorted from best to least preferred.
func RankClaudeModels(models []string) []string {
	return agent.RankModels(models, claudeModelTier)
}

func claudeModelTier(lower string, major, minor, _ int) int {
	name := lower
	if slash := strings.LastIndex(lower, "/"); slash >= 0 {
		name = lower[slash+1:]
	}

	// Skip pure OpenAI-family models so shared OpenAI /v1/models lists never pollute Claude defaults.
	for _, oaPrefix := range []string{"gpt-", "chatgpt-", "o1-", "o1", "o3-", "o3", "o4-", "codex-"} {
		if name == oaPrefix || strings.HasPrefix(name, oaPrefix) {
			return -1
		}
	}

	if strings.HasPrefix(name, "claude-") {
		// Reject lightweight Haiku models as automatic primary coding model defaults.
		if strings.Contains(name, "haiku") {
			return -1
		}
		switch {
		case strings.Contains(name, "sonnet"):
			switch {
			case major >= 4:
				return 90
			case major == 3 && minor >= 7:
				return 75
			case major == 3 && minor >= 5:
				return 70
			default:
				return 60
			}
		case strings.Contains(name, "opus"):
			if major >= 4 {
				return 85
			}
			return 55
		default:
			return 55
		}
	}

	// Domestic Anthropic-compatible coding models
	switch {
	case strings.HasPrefix(name, "glm-5") || strings.HasPrefix(name, "glm-4"):
		return 50
	case strings.Contains(name, "deepseek-chat") || strings.Contains(name, "deepseek-v3") || strings.Contains(name, "deepseek-coder"):
		return 48
	case strings.HasPrefix(name, "kimi-k2") || strings.HasPrefix(name, "kimi-") || strings.HasPrefix(name, "moonshot-"):
		return 46
	case strings.Contains(name, "qwen3-coder") || strings.Contains(name, "qwen-coder") || strings.Contains(name, "qwen2.5-coder"):
		return 45
	case strings.Contains(name, "deepseek"):
		return 42
	case strings.HasPrefix(name, "qwen"):
		return 40
	case strings.HasPrefix(name, "minimax") || strings.Contains(name, "abab"):
		return 38
	default:
		return 10
	}
}
