package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const (
	RedactedPlaceholder      = "[已脱敏]"
	RedactedPlaceholderEN    = "[REDACTED]"
	EmptySecretPlaceholder   = "(空)"
	EmptySecretPlaceholderEN = "(empty)"
	MaxSanitizedRequestIDLen = 128
	keyPreFilter             = `[A-Za-z0-9_-]*(?:key|secret|passwd|password|pwd|token|credential|session[_-]?id|cookie|authorization)[A-Za-z0-9_-]*`
	kvLeftBoundary           = `(?:^|\\[nrt]|[^A-Za-z0-9_\\-])`
)

// Placeholder returns the localized redaction placeholder for the active UI locale.
func Placeholder() string {
	return i18n.T(RedactedPlaceholder, RedactedPlaceholderEN)
}

// EmptyPlaceholder returns the localized empty-secret placeholder for the active UI locale.
func EmptyPlaceholder() string {
	return i18n.T(EmptySecretPlaceholder, EmptySecretPlaceholderEN)
}

// IsRedactedPlaceholder reports whether s equals either the Chinese or English redaction marker.
func IsRedactedPlaceholder(s string) bool {
	trimmed := strings.TrimSpace(s)
	return trimmed == RedactedPlaceholder || trimmed == RedactedPlaceholderEN
}

var (
	reSKOrRKToken        = regexp.MustCompile(`\b(?:sk-|rk-|xai-|nvapi-|gsk_|hf_|ghp_|github_pat_)[A-Za-z0-9_-]{8,}|\bAKIA[0-9A-Z]{16}\b|\bya29\.[0-9A-Za-z_-]{8,}(?:\.[0-9A-Za-z_-]+)*`)
	reGoogleAPIKey       = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)
	reStandaloneJWT      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)
	reAuthScheme         = regexp.MustCompile(`(?i)\b((?:Bearer|Basic)\s+)(\[已脱敏\]|\[REDACTED\]|[A-Za-z0-9._~+/=-]+)`)
	reHeaderDigest       = regexp.MustCompile(`(?i)(` + kvLeftBoundary + `(?:proxy[_-])?authorization\s*[:=]\s*Digest\s+)([^\r\n;]+)`)
	reHeaderAuth         = regexp.MustCompile(`(?i)(` + kvLeftBoundary + `(?:\\"|["'])?(?:proxy[_-])?authorization(?:\\"|["'])?\s*[:=]\s*(?:\\"|["'])?(?:(?:Bearer|Basic|Token|Api-?Key|Key|NTLM|Digest|Negotiate)\s+)?)(\[已脱敏\]|\[REDACTED\]|[^\s"'` + "`" + `\\,;&)}{]+)`)
	reCookieHeader       = regexp.MustCompile(`(?i)(` + kvLeftBoundary + `(?:set[_-])?cookie\s*:\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\r\n"'` + "`" + `\\]+)`)
	reQueryParam         = regexp.MustCompile(`(?i)([?&])(` + keyPreFilter + `)(=)([^&\s#"'` + "`" + `\\]+)`)
	reEscapedKV          = regexp.MustCompile(`(?i)(` + kvLeftBoundary + `(?:\\")?)(` + keyPreFilter + `)((?:\\")?\s*[:=]\s*\\")((?:[^"\\\r\n]|\\.)+)(\\")`)
	reTripleDoubleKV     = regexp.MustCompile(`(?is)(` + kvLeftBoundary + `["']?)(` + keyPreFilter + `)(["']?\s*[:=]\s*""")((?:[^"]|"(?:[^"]|"[^"]))+)(""")`)
	reTripleSingleKV     = regexp.MustCompile(`(?is)(` + kvLeftBoundary + `["']?)(` + keyPreFilter + `)(["']?\s*[:=]\s*''')((?:[^']|'(?:[^']|'[^']))+)(''')`)
	reDoubleKV           = regexp.MustCompile(`(?i)(` + kvLeftBoundary + `["']?)(` + keyPreFilter + `)(["']?\s*[:=]\s*")((?:[^"\\\r\n]|\\.)+)(")`)
	reSingleKV           = regexp.MustCompile(`(?i)(` + kvLeftBoundary + `["']?)(` + keyPreFilter + `)(["']?\s*[:=]\s*')([^'\r\n]+)(')`)
	rePlainKV            = regexp.MustCompile(`(?i)(` + kvLeftBoundary + `)(` + keyPreFilter + `)(\s*[:=]\s*)(\[已脱敏\]|\[REDACTED\]|[^\s"'` + "`" + `\\,;&)}{]+)`)
	reURIToken           = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^\s"'` + "`" + `<>()（）{}，。]+`)
	reURLUserinfo        = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^\s"'` + "`" + `<>,;/]+)@([A-Za-z0-9.\[\]:-]+)`)
	reURLUserinfoColon   = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/\s"'` + "`" + `<>,;:]+:[^\s"'` + "`" + `<>,;]+)@([A-Za-z0-9.\[\]-]+:[0-9]{1,5}|\[[0-9a-fA-F:]+\](?::[0-9]{1,5})?|(?:[A-Za-z0-9-]+\.)+[A-Za-z0-9-]+|localhost\b)`)
	reWinINETAuth        = regexp.MustCompile(`(?i)\b((?:http|https|socks|socks5|socks5h)=)([^\s"'` + "`" + `;,<>/]+)@([A-Za-z0-9.\[\]:-]+)`)
	reSchemelessUserinfo = regexp.MustCompile(`(?i)(^|[\s"'` + "`" + `=;(（])([A-Za-z0-9._\\-]+:[^\s"'` + "`" + `<>()（）;,/@]+)@([A-Za-z0-9.\[\]-]+:[0-9]{1,5})`)
)

// MinRegisteredSecretLen is the minimum trimmed length required for exact-match
// secret registration and redaction so short typo fragments cannot corrupt logs/UI.
const MinRegisteredSecretLen = 6

// DefaultSecretEnvVars lists environment variables whose values are automatically
// collected for exact-match redaction in logs and JSON output.
var DefaultSecretEnvVars = []string{
	"AGENT_ONBOARD_API_KEY",
	"CODEX_API_KEY",
	"OPENAI_API_KEY",
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
	"GEMINI_API_KEY",
	"AGY_LLM_GATEWAY_API_KEY",
}

// CollectEnvSecrets merges explicit secrets with values from DefaultSecretEnvVars,
// enforcing MinRegisteredSecretLen and deduplicating exact matches.
func CollectEnvSecrets(explicit ...string) []string {
	all := make([]string, 0, len(explicit)+len(DefaultSecretEnvVars))
	seen := make(map[string]struct{}, len(explicit)+len(DefaultSecretEnvVars))
	add := func(raw string) {
		if trimmed := strings.TrimSpace(raw); len(trimmed) >= MinRegisteredSecretLen {
			if _, dup := seen[trimmed]; !dup {
				seen[trimmed] = struct{}{}
				all = append(all, trimmed)
			}
		}
	}
	for _, s := range explicit {
		add(s)
	}
	for _, envKey := range DefaultSecretEnvVars {
		add(os.Getenv(envKey))
	}
	return all
}

// StripANSI removes ANSI CSI/OSC escape sequences and non-whitespace control
// characters (preserving \n, \r, \t) while leaving normal UTF-8 text intact.
func StripANSI(s string) string {
	needsStrip := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b < 0x20 && b != '\n' && b != '\r' && b != '\t') || b == 0x7f || b == 0xc2 {
			needsStrip = true
			break
		}
	}
	if !needsStrip {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			if i+1 >= len(s) {
				break
			}
			switch s[i+1] {
			case '[': // CSI: ESC [ [0-?]* [ -/]* [@-~]
				j := i + 2
				for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
					j++
				}
				for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
					j++
				}
				if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
					i = j + 1
				} else {
					i += 2
				}
			case ']': // OSC: ESC ] ... (BEL | ST)
				j := i + 2
				for j < len(s) && s[j] != 0x07 && s[j] != 0x1b {
					j++
				}
				if j < len(s) && s[j] == 0x07 {
					i = j + 1
				} else if j+1 < len(s) && s[j] == 0x1b && s[j+1] == '\\' {
					i = j + 2
				} else {
					i = j
				}
			case 'P', 'X', '^', '_': // DCS, SOS, PM, APC: ESC <type> ... ST (ESC \ or C1 0x9C)
				j := i + 2
				for j < len(s) {
					if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
						j += 2
						break
					}
					if s[j] == 0xc2 && j+1 < len(s) && s[j+1] == 0x9c {
						j += 2
						break
					}
					j++
				}
				i = j
			default:
				i += 2
			}
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if r != '\n' && r != '\r' && r != '\t' && unicode.IsControl(r) {
			i += w
			continue
		}
		b.WriteString(s[i : i+w])
		i += w
	}
	return b.String()
}

// ScrubLogText scrubs known secrets (including DefaultSecretEnvVars), URL/proxy
// credentials, tokens, and sensitive KV pairs.
func ScrubLogText(text string, secrets ...string) string {
	return ScrubText(text, CollectEnvSecrets(secrets...)...)
}

// ScrubJSONBytes scrubs sensitive JSON keys and text values (including DefaultSecretEnvVars).
func ScrubJSONBytes(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	return ScrubJSONWithTransform(raw, indent, nil, CollectEnvSecrets(secrets...)...)
}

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
		if trimmed := strings.TrimSpace(s); len(trimmed) >= MinRegisteredSecretLen {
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
		return EmptyPlaceholder()
	}
	runes := []rune(s)
	if len(runes) <= 16 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:6]) + "..." + string(runes[len(runes)-4:])
}

// Redact replaces every non-empty secret occurrence in text with the localized placeholder, longest-first.
func Redact(text string, secrets ...string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	placeholder := Placeholder()
	ordered := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if trimmed := strings.TrimSpace(s); len(trimmed) >= MinRegisteredSecretLen {
			ordered = append(ordered, trimmed)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	out := text
	for _, s := range ordered {
		out = strings.ReplaceAll(out, s, placeholder)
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
	if (strings.HasPrefix(norm, "has") && !strings.HasPrefix(norm, "hash")) ||
		(strings.HasPrefix(norm, "is") && !strings.HasPrefix(norm, "isolat") && !strings.HasPrefix(norm, "issue")) {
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

func isSensitiveQueryKey(key string) bool {
	if IsSensitiveKey(key) {
		return true
	}
	norm := strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(strings.TrimSpace(key)))
	switch norm {
	case "key", "accesskey", "authkey", "clientkey":
		return true
	default:
		return false
	}
}

func trimTrailingAuthPunct(s string) (core, suffix string) {
	end := len(s)
	for end > 0 {
		switch s[end-1] {
		case '.', ',', ';', ':', '-', '/':
			end--
		default:
			return s[:end], s[end:]
		}
	}
	return "", s
}

func isLikelyAuthToken(core string) bool {
	if core == "" || IsRedactedPlaceholder(core) || len(core) < 4 {
		return false
	}
	lower := strings.ToLower(core)
	if strings.HasPrefix(lower, "sk-") || strings.HasPrefix(lower, "rk-") || strings.HasPrefix(lower, "eyj") || strings.HasPrefix(core, "AIza") {
		return true
	}
	if len(core) >= 8 && strings.HasSuffix(core, "=") {
		return true
	}
	for i := 0; i < len(core); i++ {
		if core[i] >= '0' && core[i] <= '9' {
			return true
		}
	}
	return len(core) >= 16
}

func stripSingleURLUserinfo(token string) (string, bool) {
	if !strings.Contains(token, "://") || !strings.ContainsRune(token, '@') {
		return token, false
	}
	end := len(token)
	for end > 0 {
		switch token[end-1] {
		case '.', ',', ';', ':':
			end--
		default:
			goto parsed
		}
	}
parsed:
	core, suffix := token[:end], token[end:]
	u, err := url.Parse(core)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User == nil {
		return token, false
	}
	u.User = nil
	rebuilt := u.String()
	if idx := strings.Index(rebuilt, "://"); idx >= 0 {
		rebuilt = rebuilt[:idx+3] + "***@" + rebuilt[idx+3:]
	}
	return rebuilt + suffix, true
}

func scrubURLCredentials(out string) string {
	if !strings.ContainsRune(out, '@') {
		return out
	}
	if strings.Contains(out, "://") {
		out = reURIToken.ReplaceAllStringFunc(out, func(tok string) string {
			if cleaned, ok := stripSingleURLUserinfo(tok); ok {
				return cleaned
			}
			return tok
		})
	}
	out = reURLUserinfo.ReplaceAllString(out, "${1}***@${3}")
	out = reURLUserinfoColon.ReplaceAllString(out, "${1}***@${3}")
	out = reWinINETAuth.ReplaceAllString(out, "${1}***@${3}")
	return reSchemelessUserinfo.ReplaceAllString(out, "${1}***@${3}")
}

// StripURLCredentials replaces embedded URL/WinINET userinfo with `***@` while preserving benign `@` paths.
func StripURLCredentials(raw string) string {
	out := strings.TrimSpace(raw)
	if !strings.ContainsRune(out, '@') {
		return out
	}
	if cleaned, ok := stripSingleURLUserinfo(out); ok {
		return cleaned
	}
	return scrubURLCredentials(out)
}

// ScrubText scrubs known secrets, URL/proxy credentials, tokens, and sensitive KV pairs.
func ScrubText(text string, secrets ...string) string {
	if text == "" {
		return ""
	}
	placeholder := Placeholder()
	out := Redact(text, secrets...)
	if strings.ContainsRune(out, '@') {
		out = scrubURLCredentials(out)
	}
	out = reSKOrRKToken.ReplaceAllString(out, placeholder)
	out = reGoogleAPIKey.ReplaceAllString(out, placeholder)
	out = reStandaloneJWT.ReplaceAllString(out, placeholder)
	out = reAuthScheme.ReplaceAllStringFunc(out, func(m string) string {
		sub := reAuthScheme.FindStringSubmatch(m)
		if len(sub) != 3 {
			return m
		}
		core, suffix := trimTrailingAuthPunct(sub[2])
		if !isLikelyAuthToken(core) {
			return m
		}
		return sub[1] + placeholder + suffix
	})
	out = reHeaderDigest.ReplaceAllStringFunc(out, func(m string) string {
		sub := reHeaderDigest.FindStringSubmatch(m)
		if len(sub) != 3 || IsRedactedPlaceholder(sub[2]) {
			return m
		}
		return sub[1] + placeholder
	})
	out = reHeaderAuth.ReplaceAllStringFunc(out, func(m string) string {
		sub := reHeaderAuth.FindStringSubmatch(m)
		if len(sub) != 3 || IsRedactedPlaceholder(sub[2]) {
			return m
		}
		return sub[1] + placeholder
	})
	out = reCookieHeader.ReplaceAllString(out, "${1}"+placeholder)
	out = reQueryParam.ReplaceAllStringFunc(out, func(m string) string {
		if sub := reQueryParam.FindStringSubmatch(m); len(sub) == 5 && isSensitiveQueryKey(sub[2]) {
			return sub[1] + sub[2] + sub[3] + placeholder
		}
		return m
	})
	for _, reKV := range []*regexp.Regexp{reEscapedKV, reTripleDoubleKV, reTripleSingleKV, reDoubleKV, reSingleKV} {
		reCur := reKV
		out = reCur.ReplaceAllStringFunc(out, func(m string) string {
			sub := reCur.FindStringSubmatch(m)
			if len(sub) == 6 && IsSensitiveKey(sub[2]) {
				v := strings.TrimSpace(sub[4])
				if v != "" && !IsRedactedPlaceholder(v) && !strings.HasSuffix(v, " "+RedactedPlaceholder) && !strings.HasSuffix(v, " "+RedactedPlaceholderEN) {
					return sub[1] + sub[2] + sub[3] + placeholder + sub[5]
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
		if sub[4] == "null" || sub[4] == "true" || sub[4] == "false" || IsRedactedPlaceholder(sub[4]) {
			return m
		}
		return sub[1] + sub[2] + sub[3] + placeholder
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
					out[outKey] = Placeholder()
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
		cut := MaxSanitizedRequestIDLen
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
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
