package claude

import (
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
)

// SelectDefaultClaudeModel chooses the best coding model from a list of model IDs:
//  1. Native/relay Claude non-Haiku models: claude-sonnet-4+/5+ > claude-opus-4+/5+ > claude-fable-5+ > claude-3-7-sonnet > claude-3-5-sonnet > other claude-*
//  2. Domestic Anthropic-compatible coding models (when no claude-* exists):
//     glm-5/glm-4 > deepseek-chat/v3/coder > kimi-k2/moonshot > qwen3-coder/qwen-coder/qwen-max > minimax
//  3. Gemini chat models: pro > flash > other gemini > flash-lite/lite (stable > preview/exp)
//  4. Other non-OpenAI chat models.
func SelectDefaultClaudeModel(models []string) string {
	return agent.SelectBestModel(models, claudeDefaultModelTier)
}

// RankClaudeModels returns valid Claude / Anthropic-compatible coding models sorted from best to least preferred
// for diagnostic display and manual selection (retaining Haiku and OpenAI-family models at lower priority).
func RankClaudeModels(models []string) []string {
	return agent.RankModels(models, claudeCatalogModelTier)
}

func stripClaudeVendorPrefix(lower string) string {
	if slash := strings.LastIndex(lower, "/"); slash >= 0 {
		return lower[slash+1:]
	}
	return lower
}

func isOpenAIFamilyModel(name string) bool {
	return strings.HasPrefix(name, "gpt-") ||
		strings.HasPrefix(name, "chatgpt-") ||
		strings.HasPrefix(name, "codex-") ||
		name == "o1" || strings.HasPrefix(name, "o1-") ||
		name == "o3" || strings.HasPrefix(name, "o3-") ||
		name == "o4" || strings.HasPrefix(name, "o4-")
}

func claudeDefaultModelTier(lower string, major, minor, _ int) int {
	name := stripClaudeVendorPrefix(lower)
	// Skip pure OpenAI-family models so shared OpenAI /v1/models lists never pollute Claude defaults.
	if isOpenAIFamilyModel(name) {
		return -1
	}
	// Reject lightweight Haiku models as automatic primary coding model defaults.
	if strings.HasPrefix(name, "claude-") && strings.Contains(name, "haiku") {
		return -1
	}
	return claudeSharedModelTier(name, major, minor)
}

func claudeCatalogModelTier(lower string, major, minor, _ int) int {
	name := stripClaudeVendorPrefix(lower)
	if isOpenAIFamilyModel(name) {
		if strings.Contains(name, "mini") || strings.Contains(name, "nano") || strings.Contains(name, "lite") || strings.Contains(name, "luna") {
			return 6
		}
		return 8
	}
	if strings.HasPrefix(name, "claude-") && strings.Contains(name, "haiku") {
		return 52
	}
	return claudeSharedModelTier(name, major, minor)
}

func claudeSharedModelTier(name string, major, minor int) int {
	if strings.HasPrefix(name, "claude-") {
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
		case strings.Contains(name, "fable"):
			if major >= 5 {
				return 82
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
	case strings.HasPrefix(name, "gemini"):
		var base int
		switch {
		case strings.Contains(name, "pro"):
			base = 34
		case strings.Contains(name, "lite"):
			base = 26
		case strings.Contains(name, "flash"):
			base = 30
		default:
			base = 28
		}
		if strings.Contains(name, "preview") || strings.Contains(name, "exp") {
			base--
		}
		return base
	default:
		return 10
	}
}
