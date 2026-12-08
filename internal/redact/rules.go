package redact

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
)

const (
	// RedactedPlaceholder is the canonical marker substituted for scrubbed secrets.
	RedactedPlaceholder = "[已脱敏]"

	// MaxSanitizedRequestIDRunes is the maximum rune length allowed for untrusted upstream Request-IDs.
	MaxSanitizedRequestIDRunes = 128

	minEnvSecretLen = 6
)

const (
	// sensitiveKeyPattern is a non-shadowing superset pre-filter for candidate sensitive keys;
	// every regex hit is verified through tokenized classifyKeySensitivity / IsSensitiveKey.
	sensitiveKeyPattern = `[A-Za-z0-9_-]*(?:key|secret|passwd|password|pwd|token|credential|session[_-]?id|bearer|cookie|authorization)[A-Za-z0-9_-]*`

	quotedOrPlainSingleToken = `(?:"(?:[^"\\\r\n]|\\.)*"|'(?:[^'\\\r\n]|\\.)*'|\\"(?:[^"\\\r\n]|\\\\\\"|\\\\\\\\|\\\\[^"\\]|\\[^"\\])*\\"|[^\s"'` + "`" + `\\,;&)}{]+)`

	authKVParamAtom = `[A-Za-z0-9_.-]+\s*=\s*(?:"(?:[^"\\\r\n]|\\.)*"|'(?:[^'\\\r\n]|\\.)*'|\\"(?:[^"\\\r\n]|\\\\\\"|\\\\\\\\|\\\\[^"\\]|\\[^"\\])*\\"|[^\s,\r\n"'` + "`" + `\\)}{]+)`

	balancedLineValue = `(?:\[已脱敏\]|"(?:[^"\\\r\n]|\\.)*"|'(?:[^'\\\r\n]|\\.)*'|\\"(?:[^"\\\r\n]|\\\\\\"|\\\\\\\\|\\\\[^"\\]|\\[^"\\])*\\"|[^\r\n"'` + "`" + `\\}{\[\])]+)+`

	balancedCookieValue = `(?:\[已脱敏\]|"(?:[^"\\\r\n]|\\.)*"|'(?:[^'\\\r\n]|\\.)*'|\\"(?:[^"\\\r\n]|\\\\\\"|\\\\\\\\|\\\\[^"\\]|\\[^"\\])*\\"|[^\r\n"'` + "`" + `\\}{\[\]]+)+`
)

var (
	// Go fmt map/http.Header slice dumps: map[Authorization:[Bearer sec] Cookie:[sid=1]]
	reGoHeaderSlice = regexp.MustCompile(`(?i)(^|[\s\[])(` + sensitiveKeyPattern + `)(:\[)((?:[^\[\]\r\n]|\[已脱敏\])+)(\])`)

	// Quoted Authorization / Proxy-Authorization KV with single-token scheme (JSON, single-quoted, JSON-escaped).
	reDoubleQuotedAuthScheme = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?(?:proxy[_-])?authorization["']?\s*[:=]\s*")([A-Za-z][A-Za-z0-9_.-]*\s+)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{=]+)(")`)
	reSingleQuotedAuthScheme = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?(?:proxy[_-])?authorization["']?\s*[:=]\s*')([A-Za-z][A-Za-z0-9_.-]*\s+)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{=]+)(')`)
	reJSONEscapedAuthScheme  = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])\\"(?:proxy[_-])?authorization\\"\s*[:=]\s*\\")([A-Za-z][A-Za-z0-9_.-]*\s+)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{=]+)(\\")`)

	// Unquoted Authorization / Proxy-Authorization with standard single-token schemes (supports quoted tokens like Bearer "secret").
	reUnquotedAuthStandardScheme = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:proxy[_-])?authorization\s*[:=]\s*(?:Bearer|Basic|Token|Api-?Key|NTLM|Negotiate|DPoP)\s+)(\[已脱敏\]|` + quotedOrPlainSingleToken + `)`)

	// Unquoted Authorization / Proxy-Authorization with k=v parameter lists (Digest, OAuth, AWS4-HMAC-SHA256, Signature, Hawk, etc.).
	reUnquotedAuthKVParams = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:proxy[_-])?authorization\s*[:=]\s*[A-Za-z][A-Za-z0-9_.-]*\s+)(` + authKVParamAtom + `(?:\s*,\s*` + authKVParamAtom + `|\s+` + authKVParamAtom + `)*)`)

	// Unquoted Authorization / Proxy-Authorization with arbitrary/custom schemes (Custom, Kerberos, AWS, etc.).
	reUnquotedAuthCustomScheme = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:proxy[_-])?authorization\s*[:=]\s*)([A-Za-z][A-Za-z0-9_.-]*)(\s+)(` + balancedLineValue + `)`)

	// Standalone Bearer / Basic credentials (quoted or unquoted; never standalone "Token" or "ApiKey" to avoid prose false positives).
	reStandaloneAuthScheme = regexp.MustCompile(`(?i)\b((?:Bearer|Basic)\s+)(\[已脱敏\]|` + quotedOrPlainSingleToken + `)`)

	// OpenAI / Anthropic / relay sk-*, sk-ant-*, sk-proj-*, rk-* API keys.
	reSKOrRKToken = regexp.MustCompile(`\b(?:sk|rk)-[A-Za-z0-9_-]{8,}`)

	// Standalone 3-part base64url JWTs (header.payload.signature).
	reStandaloneJWT = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)

	// URL query string credentials (?api_key=..., &token=...).
	reQuerySecret = regexp.MustCompile(`(?i)([?&])(` + sensitiveKeyPattern + `)(=)([^&\s#"'` + "`" + `\\]+)`)

	// TOML triple-quoted multiline basic ("""...""") and literal ('''...''') strings, plus JSON-escaped triple quotes.
	reJSONEscapedTripleKV  = regexp.MustCompile(`(?is)((?:^|[^A-Za-z0-9_\\-])(?:\\")?)(` + sensitiveKeyPattern + `)((?:\\")?\s*[:=]\s*\\"\\"\\")(.*?)(\\"\\"\\")`)
	reTripleDoubleQuotedKV = regexp.MustCompile(`(?is)((?:^|[^A-Za-z0-9_\\-])["']?)(` + sensitiveKeyPattern + `)(["']?\s*[:=]\s*""")(.*?)("{3,5})`)
	reTripleSingleQuotedKV = regexp.MustCompile(`(?is)((?:^|[^A-Za-z0-9_\\-])["']?)(` + sensitiveKeyPattern + `)(["']?\s*[:=]\s*''')(.*?)('{3,5})`)

	// JSON-escaped quoted KV: \"api_key\": \"value\" or api_key = \"value\".
	reJSONEscapedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:\\")?)(` + sensitiveKeyPattern + `)((?:\\")?\s*[:=]\s*\\")((?:[^"\\]|\\\\\\\\|\\\\\\"|\\\\[^"\\]|\\[^"\\])+)(\\")`)

	// Double-quoted JSON/TOML/KV: "api_key": "value" or api_key = "value".
	reDoubleQuotedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?)(` + sensitiveKeyPattern + `)(["']?\s*[:=]\s*")((?:[^"\\]|\\.)+)(")`)

	// Single-quoted TOML/KV: 'api_key': 'value' or api_key = 'value'.
	reSingleQuotedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?)(` + sensitiveKeyPattern + `)(["']?\s*[:=]\s*')((?:[^'\\]|\\.)+)(')`)

	// Unquoted Cookie / Set-Cookie header (supports quoted cookie attributes while preserving enclosing JSON quotes).
	reUnquotedCookie = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:set[_-])?cookie)(\s*:\s*)(` + balancedCookieValue + `)`)

	// Unquoted KV / HTTP header: api_key=value or X-API-Key: value.
	reUnquotedKV = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_\\-])(` + sensitiveKeyPattern + `)(\s*[:=]\s*)([^\s"'` + "`" + `\\,;&)}{]+)`)

	// ANSI escape sequences (CSI, OSC, and 2-byte Fe escapes) for Request-ID sanitization.
	reANSIEscape = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-_])`)
)

// SecretRegistry is a concurrency-safe store of caller-registered runtime secrets
// sorted longest-first for deterministic redaction.
type SecretRegistry struct {
	mu      sync.RWMutex
	seen    map[string]struct{}
	ordered []string
}

// NewSecretRegistry creates a SecretRegistry pre-populated with any non-empty secrets.
func NewSecretRegistry(secrets ...string) *SecretRegistry {
	r := &SecretRegistry{
		seen: make(map[string]struct{}),
	}
	r.Register(secrets...)
	return r
}

// Register adds one or more runtime secrets (ignoring empty/whitespace strings) and
// maintains longest-first ordering.
func (r *SecretRegistry) Register(secrets ...string) {
	if r == nil || len(secrets) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = make(map[string]struct{})
	}
	added := false
	for _, raw := range secrets {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, exists := r.seen[s]; exists {
			continue
		}
		r.seen[s] = struct{}{}
		r.ordered = append(r.ordered, s)
		added = true
	}
	if added && len(r.ordered) > 1 {
		sortSecretsLongestFirst(r.ordered)
	}
}

// RegisterEnv reads the named environment variables using getenv (defaulting to os.Getenv
// only when getenv is nil) and registers values of length >= 6 bytes so short values
// never over-redact normal words.
func (r *SecretRegistry) RegisterEnv(getenv func(string) string, keys ...string) {
	if r == nil || len(keys) == 0 {
		return
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	var vals []string
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if v := strings.TrimSpace(getenv(k)); len(v) >= minEnvSecretLen {
			vals = append(vals, v)
		}
	}
	r.Register(vals...)
}

// Secrets returns a defensive copy of registered secrets sorted longest-first.
func (r *SecretRegistry) Secrets() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.ordered) == 0 {
		return nil
	}
	cp := make([]string, len(r.ordered))
	copy(cp, r.ordered)
	return cp
}

// Redact replaces registered and extra secrets in text longest-first.
func (r *SecretRegistry) Redact(text string, extraSecrets ...string) string {
	return redactWithOrderedSecrets(text, r.mergedSecrets(extraSecrets))
}

// ScrubText scrubs registered secrets, extra secrets, and all credential/header/URL/TOML/JWT patterns.
func (r *SecretRegistry) ScrubText(text string, extraSecrets ...string) string {
	return scrubTextWithOrderedSecrets(text, r.mergedSecrets(extraSecrets))
}

// ScrubJSON scrubs a JSON document using registered and extra secrets.
func (r *SecretRegistry) ScrubJSON(raw []byte, indent bool, extraSecrets ...string) ([]byte, bool, error) {
	return ScrubJSONWithTransform(raw, indent, nil, r.mergedSecrets(extraSecrets)...)
}

// ScrubJSONWithTransform scrubs a JSON document and applies transform using registered and extra secrets.
func (r *SecretRegistry) ScrubJSONWithTransform(raw []byte, indent bool, transform func(string) string, extraSecrets ...string) ([]byte, bool, error) {
	return ScrubJSONWithTransform(raw, indent, transform, r.mergedSecrets(extraSecrets)...)
}

// SanitizeRequestID sanitizes an upstream Request-ID using registered and extra secrets.
func (r *SecretRegistry) SanitizeRequestID(raw string, extraSecrets ...string) string {
	return sanitizeRequestIDWithOrderedSecrets(raw, r.mergedSecrets(extraSecrets))
}

func (r *SecretRegistry) mergedSecrets(extra []string) []string {
	base := r.Secrets()
	if len(extra) == 0 {
		return base
	}
	if len(base) == 0 {
		return normalizeSecrets(extra)
	}
	combined := make([]string, 0, len(base)+len(extra))
	combined = append(combined, base...)
	combined = append(combined, extra...)
	return normalizeSecrets(combined)
}

func normalizeSecrets(secrets []string) []string {
	if len(secrets) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(secrets))
	ordered := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		s := strings.TrimSpace(secret)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		ordered = append(ordered, s)
	}
	if len(ordered) > 1 {
		sortSecretsLongestFirst(ordered)
	}
	return ordered
}

func sortSecretsLongestFirst(s []string) {
	sort.SliceStable(s, func(i, j int) bool {
		return len(s[i]) > len(s[j])
	})
}

// Redact replaces every non-empty secret occurrence in text with `[已脱敏]`.
// Secrets are applied longest-first without mutating the caller's slice.
func Redact(text string, secrets ...string) string {
	return redactWithOrderedSecrets(text, normalizeSecrets(secrets))
}

func redactWithOrderedSecrets(text string, orderedSecrets []string) string {
	if text == "" || len(orderedSecrets) == 0 {
		return text
	}
	out := text
	for _, s := range orderedSecrets {
		out = strings.ReplaceAll(out, s, RedactedPlaceholder)
	}
	return out
}

// ScrubText applies caller-provided secret redaction plus comprehensive defensive scrubbing
// across URL/WinINET/env proxy credentials, Go `map[Authorization:[...]]` dumps, quoted and
// unquoted `Authorization`/`Proxy-Authorization` headers across all schemes, standalone
// `Bearer`/`Basic` tokens, `Cookie`/`Set-Cookie` headers, `sk-*`/`rk-*` API keys, standalone
// 3-part JWTs, URL query secrets, TOML single/double/triple-quoted secrets, and JSON/KV fields.
func ScrubText(text string, secrets ...string) string {
	return scrubTextWithOrderedSecrets(text, normalizeSecrets(secrets))
}

// ScrubLogText is an alias for ScrubText providing 1:1 drop-in compatibility with `ui.ScrubLogText`.
func ScrubLogText(text string, secrets ...string) string {
	return ScrubText(text, secrets...)
}

func scrubTextWithOrderedSecrets(text string, orderedSecrets []string) string {
	if text == "" {
		return ""
	}
	out := redactWithOrderedSecrets(text, orderedSecrets)
	out = ScrubProxyAndURLCredentials(out)
	out = replaceGoHeaderSlices(out)
	out = replaceQuotedAuthScheme(reJSONEscapedAuthScheme, out)
	out = replaceQuotedAuthScheme(reDoubleQuotedAuthScheme, out)
	out = replaceQuotedAuthScheme(reSingleQuotedAuthScheme, out)
	out = replaceSimpleTokenAuth(reUnquotedAuthStandardScheme, out)
	out = reUnquotedAuthKVParams.ReplaceAllString(out, "${1}"+RedactedPlaceholder)
	out = replaceCustomUnquotedAuth(out)
	out = replaceSimpleTokenAuth(reStandaloneAuthScheme, out)
	out = reSKOrRKToken.ReplaceAllString(out, RedactedPlaceholder)
	out = reStandaloneJWT.ReplaceAllString(out, RedactedPlaceholder)
	out = replaceQuerySecret(out)
	out = replaceQuotedKV(reJSONEscapedTripleKV, out, true)
	out = replaceQuotedKV(reTripleDoubleQuotedKV, out, true)
	out = replaceQuotedKV(reTripleSingleQuotedKV, out, true)
	out = replaceQuotedKV(reJSONEscapedKV, out, false)
	out = replaceQuotedKV(reDoubleQuotedKV, out, false)
	out = replaceQuotedKV(reSingleQuotedKV, out, false)
	out = replaceUnquotedCookie(out)
	out = replaceUnquotedKV(out)
	return out
}

func replaceGoHeaderSlices(s string) string {
	if !strings.Contains(s, ":[") {
		return s
	}
	return reGoHeaderSlice.ReplaceAllStringFunc(s, func(match string) string {
		sub := reGoHeaderSlice.FindStringSubmatch(match)
		if len(sub) != 6 {
			return match
		}
		key := sub[2]
		if !IsSensitiveKey(key) {
			return match
		}
		inner := strings.TrimSpace(sub[4])
		if inner == "" || isAlreadyRedactedValue(inner) {
			return match
		}
		if isAuthHeaderName(key) {
			if sp := strings.IndexAny(inner, " \t"); sp > 0 && isAuthSchemeWord(inner[:sp]) {
				rest := strings.TrimSpace(inner[sp+1:])
				if rest != "" {
					return sub[1] + sub[2] + sub[3] + inner[:sp] + " " + RedactedPlaceholder + sub[5]
				}
			}
		}
		return sub[1] + sub[2] + sub[3] + RedactedPlaceholder + sub[5]
	})
}

func replaceQuotedAuthScheme(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) != 5 {
			return match
		}
		if strings.TrimSpace(sub[3]) == RedactedPlaceholder {
			return match
		}
		return sub[1] + sub[2] + RedactedPlaceholder + sub[4]
	})
}

func replaceSimpleTokenAuth(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		tok := strings.TrimSpace(sub[2])
		if tok == "" || isAlreadyRedactedValue(unquoteToken(tok)) {
			return match
		}
		return sub[1] + RedactedPlaceholder
	})
}

func replaceCustomUnquotedAuth(s string) string {
	return reUnquotedAuthCustomScheme.ReplaceAllStringFunc(s, func(match string) string {
		sub := reUnquotedAuthCustomScheme.FindStringSubmatch(match)
		if len(sub) != 5 {
			return match
		}
		scheme := sub[2]
		if isStandardSingleTokenAuthScheme(scheme) {
			return match
		}
		val := strings.TrimSpace(sub[4])
		if val == "" || isAlreadyRedactedValue(unquoteToken(val)) || strings.HasPrefix(val, RedactedPlaceholder) {
			return match
		}
		return sub[1] + scheme + sub[3] + RedactedPlaceholder
	})
}

func replaceQuerySecret(s string) string {
	if !strings.ContainsAny(s, "?&") {
		return s
	}
	return reQuerySecret.ReplaceAllStringFunc(s, func(match string) string {
		sub := reQuerySecret.FindStringSubmatch(match)
		if len(sub) != 5 {
			return match
		}
		sens := classifyKeySensitivity(sub[2])
		val := strings.TrimSpace(sub[4])
		if sens == keyNotSensitive || val == "" || isAlreadyRedactedValue(val) {
			return match
		}
		if sens == keyBoolPrefixedSensitive && isBooleanOrFlagLiteral(val) {
			return match
		}
		return sub[1] + sub[2] + sub[3] + RedactedPlaceholder
	})
}

func replaceQuotedKV(re *regexp.Regexp, s string, allowEmptyCheck bool) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) != 6 {
			return match
		}
		sens := classifyKeySensitivity(sub[2])
		if sens == keyNotSensitive {
			return match
		}
		val := sub[4]
		trimmed := strings.TrimSpace(val)
		if (allowEmptyCheck && val == "") || isAlreadyRedactedValue(trimmed) {
			return match
		}
		if sens == keyBoolPrefixedSensitive && isBooleanOrFlagLiteral(trimmed) {
			return match
		}
		return sub[1] + sub[2] + sub[3] + RedactedPlaceholder + sub[5]
	})
}

func replaceUnquotedCookie(s string) string {
	return reUnquotedCookie.ReplaceAllStringFunc(s, func(match string) string {
		sub := reUnquotedCookie.FindStringSubmatch(match)
		if len(sub) != 4 {
			return match
		}
		// Skip Go map slice syntax `Cookie:[...]` already handled by replaceGoHeaderSlices.
		if sub[2] == ":" && strings.HasPrefix(sub[3], "[") {
			return match
		}
		if strings.TrimSpace(sub[3]) == RedactedPlaceholder {
			return match
		}
		return sub[1] + sub[2] + RedactedPlaceholder
	})
}

func replaceUnquotedKV(s string) string {
	locs := reUnquotedKV.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	changed := false

	for _, loc := range locs {
		if len(loc) < 10 {
			continue
		}
		matchEnd := loc[1]
		key := s[loc[4]:loc[5]]
		sep := s[loc[6]:loc[7]]
		val := s[loc[8]:loc[9]]

		// Preserve POSIX shell working-directory entries (`PWD=/path`, `OLDPWD=/path`) in plain text.
		if key == "PWD" || key == "OLDPWD" {
			continue
		}

		// Skip Go map slice syntax `Key:[...]` already handled by replaceGoHeaderSlices.
		if strings.TrimSpace(sep) == ":" && sep == ":" && strings.HasPrefix(val, "[") {
			continue
		}

		sens := classifyKeySensitivity(key)
		if sens == keyNotSensitive {
			continue
		}
		trimmedVal := strings.TrimSpace(val)
		if trimmedVal == "" || isAlreadyRedactedValue(trimmedVal) {
			continue
		}
		lower := strings.ToLower(trimmedVal)
		switch lower {
		case "true", "false", "null", "nil", "none":
			continue
		}
		if sens == keyBoolPrefixedSensitive && isBooleanOrFlagLiteral(trimmedVal) {
			continue
		}

		// If key is Authorization / Proxy-Authorization and val is a scheme word already followed
		// by `[已脱敏]` (e.g. `Authorization: Custom [已脱敏]`), keep `<Scheme> [已脱敏]` intact.
		if isAuthHeaderName(key) {
			if isStandardSingleTokenAuthScheme(trimmedVal) || strings.EqualFold(trimmedVal, "digest") {
				continue
			}
			after := strings.TrimLeft(s[matchEnd:], " \t")
			if strings.HasPrefix(after, RedactedPlaceholder) {
				continue
			}
		}

		if !changed {
			b.Grow(len(s))
			changed = true
		}
		b.WriteString(s[last:loc[8]])
		b.WriteString(RedactedPlaceholder)
		last = matchEnd
	}

	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func isAlreadyRedactedValue(val string) bool {
	v := strings.TrimSpace(val)
	if v == RedactedPlaceholder {
		return true
	}
	if sp := strings.IndexAny(v, " \t"); sp > 0 && isAuthSchemeWord(v[:sp]) {
		if strings.TrimSpace(v[sp+1:]) == RedactedPlaceholder {
			return true
		}
	}
	return false
}

func isAuthHeaderName(key string) bool {
	k := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(key), "-", "_"))
	return k == "authorization" || k == "proxy_authorization"
}

func isAuthSchemeWord(s string) bool {
	if s == "" || !isASCIILetter(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !isASCIILetter(c) && !(c >= '0' && c <= '9') && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func isStandardSingleTokenAuthScheme(scheme string) bool {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "bearer", "basic", "token", "apikey", "api-key", "ntlm", "negotiate", "dpop":
		return true
	}
	return false
}

func isBooleanOrFlagLiteral(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "true", "false", "0", "1", "null", "nil":
		return true
	}
	return false
}

func unquoteToken(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 4 && strings.HasPrefix(s, `\"`) && strings.HasSuffix(s, `\"`) {
		return strings.TrimSpace(s[2 : len(s)-2])
	}
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// SanitizeRequestID scrubs an untrusted upstream `Request-Id` / `X-Request-Id` value for safe
// terminal and log display (`NS-P1-7`):
//  1. Strips ANSI terminal escape sequences (`CSI`, `OSC`, `ESC`) and all control / bidi-override runes.
//  2. Applies `ScrubText(..., secrets...)` BEFORE length truncation so echoed secrets cannot be
//     split across the truncation boundary.
//  3. Caps the result rune-safely to `MaxSanitizedRequestIDRunes` (128 runes).
func SanitizeRequestID(raw string, secrets ...string) string {
	return sanitizeRequestIDWithOrderedSecrets(raw, normalizeSecrets(secrets))
}

// ExtractRequestID extracts `Request-Id` (preferred) or `X-Request-Id` (case-insensitively)
// from HTTP response headers (`http.Header` / `map[string][]string`) and sanitizes it via `SanitizeRequestID`.
func ExtractRequestID(headers map[string][]string, secrets ...string) string {
	if len(headers) == 0 {
		return ""
	}
	orderedSecrets := normalizeSecrets(secrets)
	for _, target := range []string{"Request-Id", "X-Request-Id"} {
		if vals, ok := headers[target]; ok {
			for _, v := range vals {
				if clean := sanitizeRequestIDWithOrderedSecrets(v, orderedSecrets); clean != "" {
					return clean
				}
			}
		}
		for k, vals := range headers {
			if strings.EqualFold(k, target) {
				for _, v := range vals {
					if clean := sanitizeRequestIDWithOrderedSecrets(v, orderedSecrets); clean != "" {
						return clean
					}
				}
			}
		}
	}
	return ""
}

func sanitizeRequestIDWithOrderedSecrets(raw string, orderedSecrets []string) string {
	if raw == "" {
		return ""
	}
	noANSI := reANSIEscape.ReplaceAllString(raw, "")
	var b strings.Builder
	b.Grow(len(noANSI))
	for _, r := range noANSI {
		if r == unicode.ReplacementChar {
			continue
		}
		if unicode.IsControl(r) || isBidiFormatRune(r) {
			if r == '\t' || r == '\n' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	if cleaned == "" {
		return ""
	}
	scrubbed := strings.TrimSpace(scrubTextWithOrderedSecrets(cleaned, orderedSecrets))
	runes := []rune(scrubbed)
	if len(runes) > MaxSanitizedRequestIDRunes {
		return string(runes[:MaxSanitizedRequestIDRunes-3]) + "..."
	}
	return scrubbed
}

func isBidiFormatRune(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F || r == 0x061C
}
