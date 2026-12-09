package claude

import (
	"sort"
	"strconv"
	"strings"
)

// SelectDefaultClaudeModel chooses the best coding model from a list of model IDs:
//  1. Native/relay Claude non-Haiku models: claude-sonnet-4+/5+ > claude-opus-4+/5+ > claude-3-7-sonnet > claude-3-5-sonnet > other claude-*
//  2. Domestic Anthropic-compatible coding models (when no claude-* exists):
//     glm-5/glm-4 > deepseek-chat/v3/coder > kimi-k2/moonshot > qwen3-coder/qwen-coder/qwen-max > minimax > other non-OpenAI chat models.
func SelectDefaultClaudeModel(models []string) string {
	ranked := RankClaudeModels(models)
	if len(ranked) == 0 {
		return ""
	}
	return ranked[0]
}

// RankClaudeModels returns valid Claude / Anthropic-compatible coding models sorted from best to least preferred.
func RankClaudeModels(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	type scored struct {
		id    string
		tier  int
		major int
		minor int
		date  int
		idx   int
	}
	seen := make(map[string]struct{}, len(models))
	candidates := make([]scored, 0, len(models))
	for idx, raw := range models {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		lower := strings.ToLower(id)
		tier := claudeModelTier(lower)
		if tier <= 0 {
			continue
		}
		major, minor, date := extractClaudeVersion(lower)
		candidates = append(candidates, scored{id: id, tier: tier, major: major, minor: minor, date: date, idx: idx})
	}
	if len(candidates) == 0 {
		return nil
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
		if a.date != b.date {
			return a.date > b.date
		}
		return a.idx < b.idx
	})
	out := make([]string, len(candidates))
	for i, c := range candidates {
		out[i] = c.id
	}
	return out
}

func claudeModelTier(lower string) int {
	for _, blocked := range []string{
		"embedding", "whisper", "tts", "dall-e", "moderation",
		"audio", "image", "realtime", "video", "rerank", "transcribe",
		"speech", "flux", "sora", "midjourney",
	} {
		if strings.Contains(lower, blocked) {
			return -1
		}
	}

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
		major, minor, _ := extractClaudeVersion(lower)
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

func extractClaudeVersion(lower string) (major, minor, date int) {
	name := lower
	if slash := strings.LastIndex(lower, "/"); slash >= 0 {
		name = lower[slash+1:]
	}
	name = strings.TrimPrefix(name, "claude-")
	tokens := strings.FieldsFunc(name, func(r rune) bool {
		return r == '-' || r == '.' || r == '_' || r == ':'
	})
	hasLatest := false
	var nums []int
	for _, tok := range tokens {
		if tok == "latest" {
			hasLatest = true
			continue
		}
		n, err := strconv.Atoi(tok)
		if err != nil {
			continue
		}
		if len(tok) == 8 && n >= 20200000 {
			if n > date {
				date = n
			}
			continue
		}
		if n >= 0 && n < 100 {
			nums = append(nums, n)
		}
	}
	if len(nums) >= 1 {
		major = nums[0]
	}
	if len(nums) >= 2 {
		minor = nums[1]
	}
	if hasLatest && date == 0 {
		date = 99999999
	}
	return major, minor, date
}
