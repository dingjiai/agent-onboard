package ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
)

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
// Secrets are applied longest-first so shorter prefixes cannot leave longer suffixes exposed.
func Redact(text string, secrets ...string) string {
	ordered := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if s := strings.TrimSpace(secret); s != "" {
			ordered = append(ordered, s)
		}
	}
	if len(ordered) > 1 {
		sort.SliceStable(ordered, func(i, j int) bool {
			return len(ordered[i]) > len(ordered[j])
		})
	}
	out := text
	for _, s := range ordered {
		out = strings.ReplaceAll(out, s, "[已脱敏]")
	}
	return out
}

// IsSensitiveKey reports whether key names a credential/secret field or header.
// It normalizes case and hyphens to underscores and explicitly excludes boolean
// status prefixes (has_*, is_*).
func IsSensitiveKey(key string) bool {
	k := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), "-", "_")
	if k == "" || strings.HasPrefix(k, "has_") || strings.HasPrefix(k, "is_") {
		return false
	}
	switch k {
	case "api_key", "apikey", "authorization", "proxy_authorization",
		"cookie", "set_cookie", "password", "passwd", "secret",
		"token", "private_key", "session_id":
		return true
	}
	for _, suffix := range []string{
		"_api_key", "_apikey", "_secret", "_password",
		"_passwd", "_token", "_private_key", "_session_id",
	} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

// ScrubJSONBytes decodes a single JSON document (preserving numeric precision via
// json.Number), recursively redacts sensitive keys via IsSensitiveKey and string
// values via ScrubLogText (without masking local paths), and re-encodes with HTML
// escaping disabled.
func ScrubJSONBytes(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false, errors.New("invalid json")
	}
	scrubbed := scrubJSONValue(val, secrets)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(scrubbed); err != nil {
		return nil, true, err
	}
	return buf.Bytes(), true, nil
}

func scrubJSONValue(v any, secrets []string) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			if IsSensitiveKey(k) {
				if val == nil {
					out[k] = nil
				} else if s, ok := val.(string); ok && s == "" {
					out[k] = ""
				} else {
					out[k] = "[已脱敏]"
				}
				continue
			}
			out[k] = scrubJSONValue(val, secrets)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, elem := range tv {
			out[i] = scrubJSONValue(elem, secrets)
		}
		return out
	case string:
		return ScrubLogText(tv, secrets...)
	default:
		return v
	}
}
