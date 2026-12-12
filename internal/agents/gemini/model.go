package gemini

import (
	"slices"
	"strings"
)

func geminiModelScore(id string) int {
	lower := strings.ToLower(strings.TrimSpace(id))
	if !strings.HasPrefix(lower, "gemini-") {
		return 0
	}
	// Demote non-coding / specialized media variants.
	for _, bad := range []string{"embedding", "imagen", "veo", "tts", "audio", "image", "vision", "aqa", "learnlm"} {
		if strings.Contains(lower, bad) {
			return 5
		}
	}
	score := 100
	switch {
	case strings.HasPrefix(lower, "gemini-3"):
		score += 40
	case strings.HasPrefix(lower, "gemini-2.5"):
		score += 35
	case strings.HasPrefix(lower, "gemini-2.0"), strings.HasPrefix(lower, "gemini-2-"):
		score += 20
	}
	switch {
	case strings.Contains(lower, "-pro"):
		score += 20
	case strings.Contains(lower, "-flash-lite"):
		score += 5
	case strings.Contains(lower, "-flash"):
		score += 12
	}
	if strings.Contains(lower, "preview") || strings.Contains(lower, "exp") {
		score -= 2
	}
	return score
}

// RankGeminiModels sorts candidate models from most to least recommended for Gemini CLI.
func RankGeminiModels(models []string) []string {
	out := make([]string, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, m := range models {
		id := strings.TrimPrefix(strings.TrimSpace(m), "models/")
		if id == "" {
			continue
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	slices.SortStableFunc(out, func(a, b string) int {
		sa, sb := geminiModelScore(a), geminiModelScore(b)
		if sa != sb {
			return sb - sa
		}
		return strings.Compare(b, a)
	})
	return out
}

// SelectDefaultGeminiModel returns the highest-ranked Gemini model, or empty if none match.
func SelectDefaultGeminiModel(models []string) string {
	for _, m := range RankGeminiModels(models) {
		if geminiModelScore(m) > 0 {
			return m
		}
	}
	return ""
}
