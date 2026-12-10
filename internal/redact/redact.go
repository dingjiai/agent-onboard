package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const (
	RedactedPlaceholder      = "[已脱敏]"
	EmptySecretPlaceholder   = "(空)"
	MaxSanitizedRequestIDLen = 128
	keyPreFilter             = `[A-Za-z0-9_-]*(?:key|secret|passwd|password|pwd|token|credential|session[_-]?id|cookie|authorization)[A-Za-z0-9_-]*`
)

var (
	reSKOrRKToken      = regexp.MustCompile(`\b(?:sk|rk)-[A-Za-z0-9_-]{8,}`)
	reStandaloneJWT    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)
	reAuthScheme       = regexp.MustCompile(`(?i)\b((?:Bearer|Basic)\s+)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{]+)`)
	reHeaderAuth       = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:\\"|["'])?(?:proxy[_-])?authorization(?:\\"|["'])?\s*[:=]\s*(?:\\"|["'])?(?:(?:Bearer|Basic|Token|Api-?Key)\s+)?)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{]+)`)
	reCookieHeader     = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:set[_-])?cookie\s*:\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\r\n"'` + "`" + `\\]+)`)
	reQueryParam       = regexp.MustCompile(`(?i)([?&])(` + keyPreFilter + `)(=)([^&\s#"'` + "`" + `\\]+)`)
	reEscapedKV        = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:\\")?)(` + keyPreFilter + `)((?:\\")?\s*[:=]\s*\\")((?:[^"\\\r\n]|\\.)+)(\\")`)
	reDoubleKV         = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?)(` + keyPreFilter + `)(["']?\s*[:=]\s*")((?:[^"\\\r\n]|\\.)+)(")`)
	reSingleKV         = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?)(` + keyPreFilter + `)(["']?\s*[:=]\s*')((?:[^'\\\r\n]|\\.)+)(')`)
	rePlainKV          = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_\\-])(` + keyPreFilter + `)(\s*[:=]\s*)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{]+)`)
	reURLUserinfo      = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^\s"'` + "`" + `<>,;/]+)@([A-Za-z0-9.\[\]:-]+)`)
	reURLUserinfoColon = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/\s"'` + "`" + `<>,;:@]+:[^\s"'` + "`" + `<>,;]+)@([A-Za-z0-9.\[\]-]+:[0-9]{1,5}|\[[0-9a-fA-F:]+\](?::[0-9]{1,5})?|(?:[A-Za-z0-9-]+\.)+[A-Za-z0-9-]+)`)
	reWinINETAuth      = regexp.MustCompile(`(?i)\b((?:http|https|socks|socks5|socks5h)=)([^\s"'` + "`" + `;,<>/]+)@([A-Za-z0-9.\[\]:-]+)`)
)

// SecretRegistry stores runtime secrets for deterministic exact-match redaction.
type SecretRegistry struct {
	mu      sync.RWMutex
	secrets map[string]struct{}
}

func NewSecretRegistry(secrets ...string) *SecretRegistry {
	r := &SecretRegistry{secrets: make(map[string]struct{})}
	r.Register(secrets...)
	return r
}

func (r *SecretRegistry) Register(secrets ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range secrets {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			r.secrets[trimmed] = struct{}{}
		}
	}
}

func (r *SecretRegistry) Secrets() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.secrets))
	for s := range r.secrets {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// MaskSecret masks sensitive credentials for terminal display on UTF-8 rune boundaries.
func MaskSecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return EmptySecretPlaceholder
	}
	runes := []rune(s)
	if len(runes) <= 16 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:6]) + "..." + string(runes[len(runes)-4:])
}

// Redact replaces every non-empty secret occurrence in text with `[已脱敏]`, longest-first.
func Redact(text string, secrets ...string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	ordered := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			ordered = append(ordered, trimmed)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	out := text
	for _, s := range ordered {
		out = strings.ReplaceAll(out, s, RedactedPlaceholder)
	}
	return out
}

// IsSensitiveKey reports whether key names a credential, secret, password, token, or cookie.
func IsSensitiveKey(key string) bool {
	raw := strings.ToLower(strings.TrimSpace(key))
	if raw == "" {
		return false
	}
	norm := strings.NewReplacer("_", "", "-", "").Replace(raw)
	if (strings.HasPrefix(norm, "has") || strings.HasPrefix(norm, "is")) && norm != "issuertoken" && norm != "issuetoken" {
		return false
	}
	switch norm {
	case "maxtokens", "maxoutputtokens", "inputtokens", "outputtokens", "tokencount",
		"totalcount", "authmode", "credentialstate", "publickey", "backupkey", "pagetoken", "nextpagetoken":
		return false
	}
	for _, kw := range []string{
		"apikey", "secret", "password", "passwd", "pwd", "authorization",
		"cookie", "credential", "privatekey", "sessionid", "authtoken",
		"accesstoken", "refreshtoken", "oauthtoken", "bearertoken", "idtoken", "issuertoken", "issuetoken",
	} {
		if strings.Contains(norm, kw) {
			return true
		}
	}
	return norm == "token" || strings.HasSuffix(raw, "_token") || strings.HasSuffix(raw, "-token")
}

// StripURLCredentials replaces embedded URL/WinINET userinfo with `***@` while preserving benign `@` paths.
func StripURLCredentials(raw string) string {
	out := strings.TrimSpace(raw)
	if !strings.ContainsRune(out, '@') {
		return out
	}
	out = reURLUserinfo.ReplaceAllString(out, "${1}***@${3}")
	out = reURLUserinfoColon.ReplaceAllString(out, "${1}***@${3}")
	return reWinINETAuth.ReplaceAllString(out, "${1}***@${3}")
}

// ScrubText scrubs known secrets, URL/proxy credentials, tokens, and sensitive KV pairs.
func ScrubText(text string, secrets ...string) string {
	if text == "" {
		return ""
	}
	out := Redact(text, secrets...)
	if strings.ContainsRune(out, '@') {
		out = reURLUserinfo.ReplaceAllString(out, "${1}***@${3}")
		out = reURLUserinfoColon.ReplaceAllString(out, "${1}***@${3}")
		out = reWinINETAuth.ReplaceAllString(out, "${1}***@${3}")
	}
	out = reSKOrRKToken.ReplaceAllString(out, RedactedPlaceholder)
	out = reStandaloneJWT.ReplaceAllString(out, RedactedPlaceholder)
	out = reAuthScheme.ReplaceAllString(out, "${1}"+RedactedPlaceholder)
	out = reHeaderAuth.ReplaceAllString(out, "${1}"+RedactedPlaceholder)
	out = reCookieHeader.ReplaceAllString(out, "${1}"+RedactedPlaceholder)
	out = reQueryParam.ReplaceAllStringFunc(out, func(m string) string {
		if sub := reQueryParam.FindStringSubmatch(m); len(sub) == 5 && IsSensitiveKey(sub[2]) {
			return sub[1] + sub[2] + sub[3] + RedactedPlaceholder
		}
		return m
	})
	for _, reKV := range []*regexp.Regexp{reEscapedKV, reDoubleKV, reSingleKV} {
		reCur := reKV
		out = reCur.ReplaceAllStringFunc(out, func(m string) string {
			sub := reCur.FindStringSubmatch(m)
			if len(sub) == 6 && IsSensitiveKey(sub[2]) {
				v := strings.TrimSpace(sub[4])
				if v != "" && v != RedactedPlaceholder && !strings.HasSuffix(v, " "+RedactedPlaceholder) {
					return sub[1] + sub[2] + sub[3] + RedactedPlaceholder + sub[5]
				}
			}
			return m
		})
	}
	out = rePlainKV.ReplaceAllStringFunc(out, func(m string) string {
		sub := rePlainKV.FindStringSubmatch(m)
		if len(sub) != 5 || !IsSensitiveKey(sub[2]) {
			return m
		}
		norm := strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(sub[2]))
		if norm == "authorization" || norm == "proxyauthorization" || norm == "cookie" || norm == "setcookie" {
			return m
		}
		if sub[4] == "null" || sub[4] == "true" || sub[4] == "false" || sub[4] == RedactedPlaceholder {
			return m
		}
		return sub[1] + sub[2] + sub[3] + RedactedPlaceholder
	})
	return out
}

func ScrubJSONWithTransform(raw []byte, indent bool, transform func(string) string, secrets ...string) ([]byte, bool, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return nil, false, errors.New("empty JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, false, errors.New("trailing JSON content")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(scrubJSONValue(val, transform, secrets...)); err != nil {
		return nil, false, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true, nil
}

func scrubJSONValue(v any, transform func(string) string, secrets ...string) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			outKey := k
			if transform != nil {
				outKey = transform(k)
			}
			if IsSensitiveKey(k) {
				if val == nil || val == "" {
					out[outKey] = val
				} else {
					out[outKey] = RedactedPlaceholder
				}
				continue
			}
			out[outKey] = scrubJSONValue(val, transform, secrets...)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = scrubJSONValue(item, transform, secrets...)
		}
		return out
	case string:
		s := ScrubText(tv, secrets...)
		if transform != nil {
			s = transform(s)
		}
		return s
	default:
		return v
	}
}

func ScrubJSONLLine(line []byte, transform func(string) string, secrets ...string) []byte {
	if out, ok, err := ScrubJSONWithTransform(line, false, transform, secrets...); err == nil && ok {
		return out
	}
	s := ScrubText(string(line), secrets...)
	if transform != nil {
		s = transform(s)
	}
	return []byte(s)
}

func SanitizeRequestID(raw string, secrets ...string) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] >= 0x20 && raw[i] <= 0x7e {
			b.WriteByte(raw[i])
		}
	}
	s := strings.TrimSpace(ScrubText(b.String(), secrets...))
	if len(s) > MaxSanitizedRequestIDLen {
		return s[:MaxSanitizedRequestIDLen]
	}
	return s
}

func ExtractRequestID(headers map[string][]string, secrets ...string) string {
	for _, want := range []string{"request-id", "x-request-id", "anthropic-request-id"} {
		for k, vals := range headers {
			if strings.EqualFold(k, want) && len(vals) > 0 {
				if id := SanitizeRequestID(vals[0], secrets...); id != "" {
					return id
				}
			}
		}
	}
	return ""
}
