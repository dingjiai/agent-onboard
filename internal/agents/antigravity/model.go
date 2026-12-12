package antigravity

import (
	"slices"
	"strings"
)

// RankModels sorts Gemini model IDs from most to least recommended for Antigravity CLI,
// filtering out non-chat models (imagen, veo, aqa, learnlm, embedding, tts).
func RankModels(models []string) []string {
	var candidates []string
	seen := map[string]struct{}{}
	for _, raw := range models {
		m := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "models/"))
		if m == "" {
			continue
		}
		low := strings.ToLower(m)
		if !strings.Contains(low, "gemini") {
			continue
		}
		if strings.Contains(low, "imagen") ||
			strings.Contains(low, "veo") ||
			strings.Contains(low, "aqa") ||
			strings.Contains(low, "learnlm") ||
			strings.Contains(low, "embedding") ||
			strings.Contains(low, "tts") {
			continue
		}
		if _, dup := seen[m]; dup {
			continue
		}
		seen[m] = struct{}{}
		candidates = append(candidates, m)
	}
	slices.SortStableFunc(candidates, func(a, b string) int {
		sa, sb := modelScore(a), modelScore(b)
		if sa != sb {
			return sb - sa
		}
		return strings.Compare(a, b)
	})
	return candidates
}

// SelectModel picks the best available Gemini model or falls back to DefaultModel.
func SelectModel(models []string) (selected string, isFallback bool) {
	ranked := RankModels(models)
	if len(ranked) == 0 {
		return DefaultModel, true
	}
	return ranked[0], false
}

func modelScore(id string) int {
	low := strings.ToLower(id)
	score := 0
	switch {
	case strings.Contains(low, "gemini-3.") || strings.Contains(low, "gemini-3-"):
		score += 400
	case strings.Contains(low, "gemini-2.5"):
		score += 300
	case strings.Contains(low, "gemini-2.0"):
		score += 200
	default:
		score += 100
	}
	switch {
	case strings.Contains(low, "pro"):
		score += 60
	case strings.Contains(low, "flash-lite"):
		score += 20
	case strings.Contains(low, "flash"):
		score += 40
	}
	if strings.Contains(low, "preview") || strings.Contains(low, "exp") {
		score -= 5
	}
	return score
}
