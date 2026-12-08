package codex

import (
	"sort"
	"strconv"
	"strings"
)

// SelectDefaultCodexModel picks the best default model for Codex CLI.
// Priority: unified flagship gpt-5.4+ > *-codex (newer version first) > gpt-5* > o3*/o4* > other coding/chat models.
// Non-coding models (embeddings, whisper, tts, dall-e, moderation, audio, image, video) are excluded.
func SelectDefaultCodexModel(models []string) string {
	if len(models) == 0 {
		return ""
	}
	type scored struct {
		id    string
		tier  int
		major int
		minor int
		idx   int
	}
	candidates := make([]scored, 0, len(models))
	for idx, m := range models {
		lower := strings.ToLower(strings.TrimSpace(m))
		if lower == "" {
			continue
		}
		maj, min := extractVersionNumbers(lower)
		tier := modelTier(lower, maj, min)
		if tier < 0 {
			continue
		}
		candidates = append(candidates, scored{
			id:    strings.TrimSpace(m),
			tier:  tier,
			major: maj,
			minor: min,
			idx:   idx,
		})
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.tier != b.tier {
			return a.tier > b.tier
		}
		if a.major != b.major {
			return a.major > b.major
		}
		if a.minor != b.minor {
			return a.minor > b.minor
		}
		return a.idx < b.idx
	})
	return candidates[0].id
}

func modelTier(lower string, major, minor int) int {
	for _, blocked := range []string{
		"embedding", "whisper", "tts", "dall-e", "moderation",
		"audio", "image", "realtime", "video", "rerank", "transcribe",
		"speech", "flux", "sora", "midjourney",
	} {
		if strings.Contains(lower, blocked) {
			return -1
		}
	}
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

func extractVersionNumbers(lower string) (major, minor int) {
	tokens := strings.FieldsFunc(lower, func(r rune) bool {
		return r == '-' || r == '_' || r == '/' || r == ':'
	})
	for _, tok := range tokens {
		tok = strings.TrimLeft(tok, "gptov")
		if tok == "" {
			continue
		}
		parts := strings.Split(tok, ".")
		m1, err1 := strconv.Atoi(parts[0])
		if err1 != nil || m1 <= 0 || m1 > 99 {
			continue
		}
		m2 := 0
		if len(parts) > 1 {
			if v, err2 := strconv.Atoi(parts[1]); err2 == nil {
				m2 = v
			}
		}
		return m1, m2
	}
	return 0, 0
}
