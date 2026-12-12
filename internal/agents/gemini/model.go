package gemini

import (
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
)

func cleanModels(models []string) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		if id := strings.TrimPrefix(strings.TrimSpace(m), "models/"); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func RankGeminiModels(models []string) []string {
	return agent.RankModels(cleanModels(models), geminiModelTier)
}
func SelectDefaultGeminiModel(models []string) string {
	return agent.SelectBestModel(cleanModels(models), geminiModelTier)
}

func geminiModelTier(lower string, major, minor, _ int) int {
	if !strings.HasPrefix(lower, "gemini-") || strings.Contains(lower, "imagen") || strings.Contains(lower, "veo") || strings.Contains(lower, "aqa") || strings.Contains(lower, "learnlm") {
		return -1
	}
	base := 50
	if major >= 3 || (major == 2 && minor >= 5) {
		base = 65
	}
	switch {
	case strings.Contains(lower, "-pro"):
		return base + 20
	case strings.Contains(lower, "-flash-lite"):
		return base + 5
	case strings.Contains(lower, "-flash"):
		return base + 12
	default:
		return base
	}
}
