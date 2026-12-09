package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	RedactedPlaceholder       = "[已脱敏]"
	EmptySecretPlaceholder    = "(空)"
	MaxSanitizedRequestIDLen  = 128
	minRegisteredEnvSecretLen = 6
	keyPreFilter              = `[A-Za-z0-9_-]*(?:key|secret|passwd|password|pwd|token|credential|session[_-]?id|cookie|authorization)[A-Za-z0-9_-]*`
)

var (
	reSKOrRKToken   = regexp.MustCompile(`\b(?:sk|rk)-[A-Za-z0-9_-]{8,}`)
	reStandaloneJWT = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)
	reAuthScheme    = regexp.MustCompile(`(?i)\b((?:Bearer|Basic)\s+)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{]+)`)
	reHeaderAuth    = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:\\"|["'])?(?:proxy[_-])?authorization(?:\\"|["'])?\s*[:=]\s*(?:\\"|["'])?(?:(?:Bearer|Basic|Token|Api-?Key)\s+)?)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{]+)`)
	reCookieHeader  = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:set[_-])?cookie\s*:\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\r\n"'` + "`" + `\\]+)`)
	reQueryParam    = regexp.MustCompile(`(?i)([?&])(` + keyPreFilter + `)(=)([^&\s#"'` + "`" + `\\]+)`)
	reEscapedKV     = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:\\")?)(` + keyPreFilter + `)((?:\\")?\s*[:=]\s*\\")((?:[^"\\\r\n]|\\\\\\\\|\\\\\\"|\\\\[^"\\]|\\[^"\\])+)(\\")`)
	reDoubleKV      = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?)(` + keyPreFilter + `)(["']?\s*[:=]\s*")((?:[^"\\\r\n]|\\.)+)(")`)
	reSingleKV      = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?)(` + keyPreFilter + `)(["']?\s*[:=]\s*')((?:[^'\\\r\n]|\\.)+)(')`)
	rePlainKV       = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_\\-])(` + keyPreFilter + `)(\s*[:=]\s*)(\[已脱敏\]|[^\s"'` + "`" + `\\,;&)}{]+)`)
	reWinINETEntry  = regexp.MustCompile(`(?i)\b((?:http|https|socks|socks5|socks5h)=)([^\s"'` + "`" + `;,<>]+)`)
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

func (r *SecretRegistry) RegisterEnv(getenv func(string) string, keys ...string) {
	if r == nil || getenv == nil {
		return
	}
	for _, k := range keys {
		if v := strings.TrimSpace(getenv(k)); len(v) >= minRegisteredEnvSecretLen {
			r.Register(v)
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

func (r *SecretRegistry) Redact(text string, extra ...string) string {
	return Redact(text, append(r.Secrets(), extra...)...)
}

func (r *SecretRegistry) ScrubText(text string, extra ...string) string {
	return ScrubText(text, append(r.Secrets(), extra...)...)
}

func (r *SecretRegistry) ScrubJSON(raw []byte, indent bool, extra ...string) ([]byte, bool, error) {
	return ScrubJSON(raw, indent, append(r.Secrets(), extra...)...)
}

func (r *SecretRegistry) ScrubJSONWithTransform(raw []byte, indent bool, fn func(string) string, extra ...string) ([]byte, bool, error) {
	return ScrubJSONWithTransform(raw, indent, fn, append(r.Secrets(), extra...)...)
}

func (r *SecretRegistry) SanitizeRequestID(raw string, extra ...string) string {
	return SanitizeRequestID(raw, append(r.Secrets(), extra...)...)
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
	if len(ordered) == 0 {
		return text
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
	if strings.HasPrefix(norm, "has") || strings.HasPrefix(norm, "is") {
		if norm != "issuertoken" && norm != "issuetoken" {
			return false
		}
	}
	switch norm {
	case "maxtokens", "maxoutputtokens", "inputtokens", "outputtokens", "tokencount",
		"totalcount", "authmode", "publickey", "backupkey", "mytoken", "pagetoken", "nextpagetoken":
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

func IsSensitiveEnvKey(key string) bool {
	trimmed := strings.TrimSpace(key)
	if strings.EqualFold(trimmed, "PWD") || strings.EqualFold(trimmed, "OLDPWD") {
		return false
	}
	return IsSensitiveKey(trimmed)
}

func isAlreadyRedactedAuthValue(v string) bool {
	t := strings.TrimSpace(v)
	return t == "" || t == RedactedPlaceholder || strings.HasSuffix(t, " "+RedactedPlaceholder)
}

func isAuthOrCookieHeaderKey(k string) bool {
	norm := strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(strings.TrimSpace(k)))
	return norm == "authorization" || norm == "proxyauthorization" || norm == "cookie" || norm == "setcookie"
}

// ScrubText scrubs known secrets, URL/proxy credentials, tokens, and sensitive KV pairs.
func ScrubText(text string, secrets ...string) string {
	if text == "" {
		return ""
	}
	out := Redact(text, secrets...)
	out = ScrubProxyAndURLCredentials(out)
	out = reSKOrRKToken.ReplaceAllString(out, RedactedPlaceholder)
	out = reStandaloneJWT.ReplaceAllString(out, RedactedPlaceholder)
	out = reAuthScheme.ReplaceAllString(out, "${1}"+RedactedPlaceholder)
	out = reHeaderAuth.ReplaceAllString(out, "${1}"+RedactedPlaceholder)
	out = reCookieHeader.ReplaceAllString(out, "${1}"+RedactedPlaceholder)
	out = reQueryParam.ReplaceAllStringFunc(out, func(m string) string {
		sub := reQueryParam.FindStringSubmatch(m)
		if len(sub) == 5 && IsSensitiveKey(sub[2]) {
			return sub[1] + sub[2] + sub[3] + RedactedPlaceholder
		}
		return m
	})
	for _, reKV := range []*regexp.Regexp{reEscapedKV, reDoubleKV, reSingleKV} {
		reCur := reKV
		out = reCur.ReplaceAllStringFunc(out, func(m string) string {
			sub := reCur.FindStringSubmatch(m)
			if len(sub) == 6 && IsSensitiveKey(sub[2]) && !isAlreadyRedactedAuthValue(sub[4]) {
				return sub[1] + sub[2] + sub[3] + RedactedPlaceholder + sub[5]
			}
			return m
		})
	}
	out = rePlainKV.ReplaceAllStringFunc(out, func(m string) string {
		sub := rePlainKV.FindStringSubmatch(m)
		if len(sub) == 5 && IsSensitiveKey(sub[2]) && !isAuthOrCookieHeaderKey(sub[2]) &&
			sub[4] != "null" && sub[4] != "true" && sub[4] != "false" && sub[4] != RedactedPlaceholder {
			return sub[1] + sub[2] + sub[3] + RedactedPlaceholder
		}
		return m
	})
	return out
}

func ScrubLogText(text string, secrets ...string) string {
	return ScrubText(text, secrets...)
}

// StripURLCredentials replaces embedded URL userinfo with `***@` while keeping benign `@` paths.
func StripURLCredentials(raw string) string {
	return ScrubProxyAndURLCredentials(strings.TrimSpace(raw))
}

// StripProxyEndpointCredentials removes userinfo, query strings, and fragments from a proxy/PAC endpoint.
func StripProxyEndpointCredentials(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	prefix, rest := "", s
	if idx := strings.Index(s, "://"); idx > 0 {
		prefix, rest = s[:idx+3], s[idx+3:]
	}
	if at, hpEnd, ok := findUserinfoAt(rest); ok {
		tail := rest[at+1+hpEnd:]
		if qf := strings.IndexAny(tail, "?#"); qf >= 0 {
			tail = tail[:qf]
		}
		return prefix + rest[at+1:at+1+hpEnd] + tail
	}
	clean := rest
	if qf := strings.IndexAny(clean, "?#"); qf >= 0 {
		clean = clean[:qf]
	}
	if strings.IndexByte(clean, '@') >= 0 {
		if hpEnd, _, ok := parseHostPortPrefix(clean); !ok || (hpEnd < len(clean) && clean[hpEnd] != '/') {
			return prefix + RedactedPlaceholder
		}
	}
	return prefix + clean
}

// ScrubProxyAndURLCredentials scrubs embedded `user:pass@` to `***@` in URLs and WinINET strings.
func ScrubProxyAndURLCredentials(text string) string {
	if strings.IndexByte(text, '@') < 0 {
		return text
	}
	out := scrubSchemeURLs(text)
	if strings.IndexByte(out, '@') >= 0 {
		out = reWinINETEntry.ReplaceAllStringFunc(out, func(m string) string {
			sub := reWinINETEntry.FindStringSubmatch(m)
			if len(sub) == 3 {
				val, suffix := splitAtNonASCIIAfterAt(sub[2])
				if at, _, ok := findUserinfoAt(val); ok && val[:at] != "***" {
					return sub[1] + "***@" + val[at+1:] + suffix
				}
			}
			return m
		})
	}
	return out
}

func splitAtNonASCIIAfterAt(s string) (string, string) {
	at := strings.IndexByte(s, '@')
	if at < 0 {
		return s, ""
	}
	for i := at + 1; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return s[:i], s[i:]
		}
	}
	return s, ""
}

func isCJKDelimRune(r rune) bool {
	switch r {
	case '（', '）', '，', '。', '；', '：', '、', '！', '？',
		'【', '】', '《', '》', '“', '”', '‘', '’', '「', '」', '『', '』', '\u3000':
		return true
	}
	return false
}

func scrubSchemeURLs(s string) string {
	var b strings.Builder
	i, last := 0, 0
	changed := false
	for i < len(s) {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			break
		}
		colonIdx := i + rel
		restStart := colonIdx + 3
		restEnd := restStart
		seenAt := false
		for restEnd < len(s) {
			c := s[restEnd]
			if c <= ' ' || c == '"' || c == '\'' || c == '`' || c == ';' || c == ',' || c == '<' || c == '>' {
				break
			}
			if c >= utf8.RuneSelf {
				r, w := utf8.DecodeRuneInString(s[restEnd:])
				if seenAt || isCJKDelimRune(r) {
					break
				}
				restEnd += w
				continue
			}
			if c == '@' {
				seenAt = true
			}
			if c == '\\' {
				j := restEnd
				for j < len(s) && s[j] == '\\' {
					j++
				}
				if j < len(s) && s[j] == '"' {
					break
				}
				restEnd = j
				continue
			}
			restEnd++
		}
		rest := strings.TrimRight(s[restStart:restEnd], ").")
		actualEnd := restStart + len(rest)
		if at, _, ok := findUserinfoAt(rest); ok && rest[:at] != "***" {
			if !changed {
				b.Grow(len(s))
				changed = true
			}
			b.WriteString(s[last:restStart])
			b.WriteString("***@")
			b.WriteString(rest[at+1:])
			last = actualEnd
		}
		if restEnd == restStart {
			i = restStart + 1
		} else {
			i = restEnd
		}
	}
	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func findUserinfoAt(rest string) (atIdx, hostPortLen int, ok bool) {
	for search := len(rest); search > 0; {
		at := strings.LastIndexByte(rest[:search], '@')
		if at < 0 {
			break
		}
		lhs, rhs := rest[:at], rest[at+1:]
		if lhs != "" {
			if hpEnd, hasPortOrIP, valid := parseHostPortPrefix(rhs); valid {
				firstDelim := strings.IndexAny(lhs, "/?#")
				if firstDelim < 0 || hasPortOrIP {
					return at, hpEnd, true
				}
				if !hasEarlierAuthorityWithPort(lhs[:firstDelim]) {
					hpLen, _, lhsHostOK := parseHostPortPrefix(lhs[:firstDelim])
					if !lhsHostOK || hpLen != firstDelim || strings.Contains(lhs[firstDelim:], ":") {
						return at, hpEnd, true
					}
				}
			}
		}
		search = at
	}
	return 0, 0, false
}

func hasEarlierAuthorityWithPort(prefixBeforeSlash string) bool {
	at := strings.LastIndexByte(prefixBeforeSlash, '@')
	if at <= 0 {
		return false
	}
	after := prefixBeforeSlash[at+1:]
	hpEnd, hasPortOrIP, ok := parseHostPortPrefix(after)
	return ok && hasPortOrIP && hpEnd == len(after)
}

func parseHostPortPrefix(s string) (end int, hasPortOrIP bool, ok bool) {
	if s == "" {
		return 0, false, false
	}
	i := 0
	if s[0] == '[' {
		closeIdx := strings.IndexByte(s, ']')
		if closeIdx <= 1 {
			return 0, false, false
		}
		ipStr := s[1:closeIdx]
		if pct := strings.IndexByte(ipStr, '%'); pct >= 0 {
			ipStr = ipStr[:pct]
		}
		if addr, err := netip.ParseAddr(ipStr); err != nil || !addr.Is6() {
			return 0, false, false
		}
		hasPortOrIP = true
		i = closeIdx + 1
	} else {
		for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= '0' && s[i] <= '9') || s[i] == '-' || s[i] == '.') {
			i++
		}
		host := s[:i]
		if host == "" || host[0] == '.' || host[len(host)-1] == '.' || strings.Contains(host, "..") {
			return 0, false, false
		}
		if _, err := netip.ParseAddr(host); err == nil || strings.EqualFold(host, "localhost") {
			hasPortOrIP = true
		}
	}
	if i < len(s) && s[i] == ':' {
		pStart := i + 1
		pEnd := pStart
		for pEnd < len(s) && s[pEnd] >= '0' && s[pEnd] <= '9' {
			pEnd++
		}
		portNum, err := strconv.Atoi(s[pStart:pEnd])
		if pEnd == pStart || err != nil || portNum < 1 || portNum > 65535 {
			return 0, false, false
		}
		hasPortOrIP = true
		i = pEnd
	}
	if i < len(s) && s[i] != '/' && s[i] != '?' && s[i] != '#' {
		return 0, false, false
	}
	return i, hasPortOrIP, true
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
	cleaned := ScrubJSONValue(val, transform, secrets...)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(cleaned); err != nil {
		return nil, false, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true, nil
}

func ScrubJSON(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	return ScrubJSONWithTransform(raw, indent, nil, secrets...)
}

func ScrubJSONBytes(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	return ScrubJSONWithTransform(raw, indent, nil, secrets...)
}

func ScrubJSONValue(v any, transform func(string) string, secrets ...string) any {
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
			out[outKey] = ScrubJSONValue(val, transform, secrets...)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = ScrubJSONValue(item, transform, secrets...)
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
		s = s[:MaxSanitizedRequestIDLen]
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
