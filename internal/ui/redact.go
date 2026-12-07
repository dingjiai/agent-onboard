package ui

import "strings"

// MaskSecret masks sensitive credentials for terminal display.
// Secrets with length <= 16 are fully masked; longer secrets show first 6 and last 4 characters.
func MaskSecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return "(空)"
	}
	if len(s) <= 16 {
		return strings.Repeat("*", len(s))
	}
	return s[:6] + "..." + s[len(s)-4:]
}

// Redact replaces every non-empty secret occurrence in text with a masked token.
func Redact(text string, secrets ...string) string {
	out := text
	for _, secret := range secrets {
		s := strings.TrimSpace(secret)
		if s == "" {
			continue
		}
		out = strings.ReplaceAll(out, s, "[已脱敏]")
	}
	return out
}
