package agent

import (
	"sort"
	"strconv"
	"strings"
	"unicode"
)

var nonCodingModelKeywords = []string{
	"embedding", "whisper", "tts", "dall-e", "moderation",
	"audio", "image", "realtime", "video", "rerank", "transcribe",
	"speech", "flux", "sora", "midjourney", "nano-banana", "veo-",
}

// IsNonCodingModel reports whether a lowercased model ID belongs to a non-coding
// modality (embeddings, speech/audio, image/video generation, moderation, rerank).
func IsNonCodingModel(lower string) bool {
	for _, blocked := range nonCodingModelKeywords {
		if strings.Contains(lower, blocked) {
			return true
		}
	}
	return false
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseThreeTokenDate(yTok, mTok, dTok string) (int, bool) {
	if len(yTok) != 4 || len(mTok) != 2 || len(dTok) != 2 ||
		!isAllASCIIDigits(yTok) || !isAllASCIIDigits(mTok) || !isAllASCIIDigits(dTok) {
		return 0, false
	}
	y, _ := strconv.Atoi(yTok)
	m, _ := strconv.Atoi(mTok)
	d, _ := strconv.Atoi(dTok)
	if y < 2020 || y > 2099 || m < 1 || m > 12 || d < 1 || d > 31 {
		return 0, false
	}
	return y*10000 + m*100 + d, true
}

// ParseModelVersion extracts (major, minor, date) version numbers from a lowercased model ID.
// Provider prefixes (e.g. "anthropic/") are ignored; 8-digit dates (>= 20200000) and hyphenated
// YYYY-MM-DD dates populate date without leaking month/day digits into (major, minor),
// and the "latest" token maps to date 99999999 when no explicit date is present.
func ParseModelVersion(lower string) (major, minor, date int) {
	name := lower
	if slash := strings.LastIndex(lower, "/"); slash >= 0 {
		name = lower[slash+1:]
	}
	tokens := strings.FieldsFunc(name, func(r rune) bool {
		return r == '-' || r == '_' || r == ':'
	})

	hasLatest := false
	var nums []int
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "latest" {
			hasLatest = true
			continue
		}
		if i+2 < len(tokens) {
			if ymd, ok := parseThreeTokenDate(tok, tokens[i+1], tokens[i+2]); ok {
				if ymd > date {
					date = ymd
				}
				i += 2
				continue
			}
		}
		trimmed := strings.TrimLeftFunc(tok, unicode.IsLetter)
		if trimmed == "" {
			continue
		}
		if len(trimmed) == 8 {
			if n, err := strconv.Atoi(trimmed); err == nil && n >= 20200000 {
				if n > date {
					date = n
				}
				continue
			}
		}
		parts := strings.Split(trimmed, ".")
		if len(parts) > 2 {
			continue
		}
		n1, err1 := strconv.Atoi(parts[0])
		if err1 != nil || n1 < 0 || n1 >= 100 {
			continue
		}
		if len(nums) == 0 && n1 == 0 {
			continue
		}
		nums = append(nums, n1)
		if len(parts) == 2 {
			if n2, err2 := strconv.Atoi(parts[1]); err2 == nil && n2 >= 0 && n2 < 100 {
				nums = append(nums, n2)
			}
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

// RankModels deduplicates and stably ranks candidate model IDs from best to least preferred.
// Non-coding models and models for which tierFn returns <= 0 are excluded.
func RankModels(models []string, tierFn func(lower string, major, minor, date int) int) []string {
	if len(models) == 0 || tierFn == nil {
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
		if IsNonCodingModel(lower) {
			continue
		}
		major, minor, date := ParseModelVersion(lower)
		tier := tierFn(lower, major, minor, date)
		if tier <= 0 {
			continue
		}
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

// SelectBestModel returns the top-ranked model from RankModels, or "" when none qualify.
func SelectBestModel(models []string, tierFn func(lower string, major, minor, date int) int) string {
	ranked := RankModels(models, tierFn)
	if len(ranked) == 0 {
		return ""
	}
	return ranked[0]
}
