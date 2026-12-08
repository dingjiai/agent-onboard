package claude

import (
	"sort"
	"strconv"
	"strings"
)

// SelectDefaultClaudeModel chooses the best Claude coding model from a list of model IDs
// in priority order:
//
//	claude-sonnet-4+/5+ > claude-opus-4+/5+ > claude-3-7-sonnet > claude-3-5-sonnet > other non-haiku/non-multimodal claude-*
//
// Returns "" if no suitable Claude model is present (callers fall back to FallbackModel).
func SelectDefaultClaudeModel(models []string) string {
	if len(models) == 0 {
		return ""
	}
	type scored struct {
		id    string
		tier  int
		major int
		minor int
		date  int
		idx   int
	}
	candidates := make([]scored, 0, len(models))
	for idx, raw := range models {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		lower := strings.ToLower(id)
		tier := claudeModelTier(lower)
		if tier <= 0 {
			continue
		}
		major, minor, date := extractClaudeVersion(lower)
		candidates = append(candidates, scored{
			id:    id,
			tier:  tier,
			major: major,
			minor: minor,
			date:  date,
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
		if a.date != b.date {
			return a.date > b.date
		}
		return a.idx < b.idx
	})
	return candidates[0].id
}

func claudeModelTier(lower string) int {
	for _, blocked := range []string{
		"embedding", "whisper", "tts", "dall-e", "moderation",
		"audio", "image", "realtime", "video", "rerank", "transcribe",
		"speech", "flux", "sora", "midjourney", "haiku",
	} {
		if strings.Contains(lower, blocked) {
			return -1
		}
	}

	name := lower
	if slash := strings.LastIndex(lower, "/"); slash >= 0 {
		name = lower[slash+1:]
	}
	if !strings.HasPrefix(name, "claude-") {
		return 0
	}

	major, minor, _ := extractClaudeVersion(lower)
	switch {
	case strings.Contains(name, "sonnet"):
		switch {
		case major >= 4:
			return 50
		case major == 3 && minor >= 7:
			return 30
		case major == 3 && minor >= 5:
			return 25
		default:
			return 20
		}
	case strings.Contains(name, "opus"):
		if major >= 4 {
			return 40
		}
		return 15
	default:
		return 15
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
