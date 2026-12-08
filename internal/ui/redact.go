package ui

import (
	"os"
	"strings"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/redact"
)

var (
	globalSecrets = redact.NewSecretRegistry()

	defaultSecretEnvVars = []string{
		"AGENT_ONBOARD_API_KEY",
		"OPENAI_API_KEY",
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_AUTH_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN",
	}
)

// RegisterSecret registers one or more runtime secrets in the package-level
// redaction registry so subsequent ScrubLogText, RedactSecrets, ScrubJSONBytes,
// and UserError outputs scrub them automatically.
func RegisterSecret(secrets ...string) {
	globalSecrets.Register(secrets...)
}

// MaskSecret masks sensitive credentials for terminal display on UTF-8 rune
// boundaries (delegating to internal/redact.MaskSecret).
func MaskSecret(secret string) string {
	return redact.MaskSecret(secret)
}

// Redact replaces every non-empty secret occurrence in text with `[已脱敏]`,
// sorted longest-first without mutating secrets.
func Redact(text string, secrets ...string) string {
	return redact.Redact(text, secrets...)
}

// RedactSecrets scrubs explicit, registered, environment, and pattern-matched
// secrets from text (alias for ScrubLogText).
func RedactSecrets(text string, secrets ...string) string {
	return ScrubLogText(text, secrets...)
}

// IsSensitiveKey reports whether key names a credential, secret, password,
// token, authorization header, cookie, or private key (delegating to internal/redact).
func IsSensitiveKey(key string) bool {
	return redact.IsSensitiveKey(key)
}

// ScrubLogText applies caller-provided, registered, and environment secret
// redaction plus comprehensive credential/header/URL/TOML/JWT scrubbing via
// internal/redact (DU-P0-1).
func ScrubLogText(text string, secrets ...string) string {
	all := collectSecrets(secrets)
	return redact.ScrubText(ScrubNonASCIIDelimitedURLCredentials(text), all...)
}

// ScrubJSONBytes decodes a single JSON document (preserving numeric precision via
// json.Number), recursively redacts sensitive keys and string values via
// internal/redact (without masking local paths), and re-encodes with HTML
// escaping disabled.
func ScrubJSONBytes(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	return redact.ScrubJSONWithTransform(raw, indent, ScrubNonASCIIDelimitedURLCredentials, collectSecrets(secrets)...)
}

// ScrubNonASCIIDelimitedURLCredentials scrubs URL/proxy userinfo when a URL or
// proxy assignment is immediately surrounded by CJK full-width punctuation
// (such as `（https://CORP\bob:secret@proxy.corp.local:8443），端口连通正常`)
// or adjacent non-ASCII prose without trailing `/` or ASCII whitespace.
func ScrubNonASCIIDelimitedURLCredentials(text string) string {
	if strings.IndexByte(text, '@') < 0 || !hasNonASCIIByte(text) {
		return text
	}

	// Pass 1: scrub segments delimited by full-width CJK punctuation/brackets (preserving UTF-8 passwords before '@').
	out := scrubSegmentsByRuneDelim(text, isCJKFullWidthDelimiterRune)
	if strings.IndexByte(out, '@') < 0 {
		return out
	}

	// Pass 2: scrub maximal contiguous US-ASCII runs containing '@' (e.g. `代理https://u:p@127.0.0.1:7890连通`).
	return scrubContiguousASCIIRuns(out)
}

func hasNonASCIIByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

func isCJKFullWidthDelimiterRune(r rune) bool {
	switch r {
	case '（', '）', '，', '。', '；', '：', '、', '！', '？',
		'【', '】', '《', '》', '“', '”', '‘', '’', '「', '」', '『', '』', '\u3000':
		return true
	}
	return false
}

func scrubSegmentsByRuneDelim(s string, isDelim func(rune) bool) string {
	var b strings.Builder
	segStart := 0
	changed := false
	for i := 0; i < len(s); {
		r, width := utf8.DecodeRuneInString(s[i:])
		if r >= utf8.RuneSelf && isDelim(r) {
			seg := s[segStart:i]
			if strings.IndexByte(seg, '@') >= 0 {
				scrubbed := redact.ScrubProxyAndURLCredentials(seg)
				if scrubbed != seg {
					if !changed {
						b.Grow(len(s))
						b.WriteString(s[:segStart])
						changed = true
					}
					b.WriteString(scrubbed)
				} else if changed {
					b.WriteString(seg)
				}
			} else if changed {
				b.WriteString(seg)
			}
			if changed {
				b.WriteString(s[i : i+width])
			}
			segStart = i + width
		}
		i += width
	}
	if segStart < len(s) {
		seg := s[segStart:]
		if strings.IndexByte(seg, '@') >= 0 {
			scrubbed := redact.ScrubProxyAndURLCredentials(seg)
			if scrubbed != seg {
				if !changed {
					b.Grow(len(s))
					b.WriteString(s[:segStart])
					changed = true
				}
				b.WriteString(scrubbed)
			} else if changed {
				b.WriteString(seg)
			}
		} else if changed {
			b.WriteString(seg)
		}
	}
	if !changed {
		return s
	}
	return b.String()
}

func scrubContiguousASCIIRuns(s string) string {
	var b strings.Builder
	i := 0
	changed := false
	for i < len(s) {
		if s[i] >= utf8.RuneSelf {
			start := i
			for i < len(s) && s[i] >= utf8.RuneSelf {
				i++
			}
			if changed {
				b.WriteString(s[start:i])
			}
			continue
		}
		start := i
		for i < len(s) && s[i] < utf8.RuneSelf {
			i++
		}
		seg := s[start:i]
		if strings.IndexByte(seg, '@') >= 0 {
			scrubbed := redact.ScrubProxyAndURLCredentials(seg)
			if scrubbed != seg {
				if !changed {
					b.Grow(len(s))
					b.WriteString(s[:start])
					changed = true
				}
				b.WriteString(scrubbed)
				continue
			}
		}
		if changed {
			b.WriteString(seg)
		}
	}
	if !changed {
		return s
	}
	return b.String()
}

func collectSecrets(explicit []string) []string {
	reg := globalSecrets.Secrets()
	all := make([]string, 0, len(explicit)+len(reg)+len(defaultSecretEnvVars))
	for _, s := range explicit {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			all = append(all, trimmed)
		}
	}
	all = append(all, reg...)
	for _, envKey := range defaultSecretEnvVars {
		if v := strings.TrimSpace(os.Getenv(envKey)); len(v) >= 6 {
			all = append(all, v)
		}
	}
	return all
}
