package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
)

type keySensitivity uint8

const (
	keyNotSensitive keySensitivity = iota
	keySensitive
	keyBoolPrefixedSensitive
)

// IsSensitiveKey reports whether key names a credential, secret, password, token,
// authorization header, cookie, or private key in config/JSON/header/query contexts.
//
// It splits camelCase, PascalCase, snake_case, and kebab-case into word tokens so:
//   - `apiKey`, `openaiapikey`, `secret_key`, `client_secret`, `access_key`, `private_key`,
//     `credential`, `credentials`, `passwd`, `password`, `pwd`, `auth_token`, `refresh_token`,
//     `id_token`, `bearer_token`, `hash_secret`, `hashed_password`, `issue_token`, `issuer_token`
//     ALL return `true`.
//   - Boolean predicate keys (`has_api_key`, `hasApiKey`, `is_secret`, `isSecret`) and metric/mode
//     keys (`max_tokens`, `token_count`, `auth_mode`, `public_key`, `backup_key`) return `false`.
//     (Note: `ScrubJSON` and `ScrubText` additionally inspect `has_*` / `is_*` sensitive keys and
//     scrub non-empty non-boolean string values such as `{"is_secret": "my-secret"}`.)
func IsSensitiveKey(key string) bool {
	return classifyKeySensitivity(key) == keySensitive
}

// IsSensitiveEnvKey reports whether an environment variable name holds a secret or credential.
// It matches `IsSensitiveKey` except that it explicitly excludes POSIX working-directory
// variables (`PWD` and `OLDPWD`), while still matching `MYSQL_PWD`, `DB_PWD`, etc.
func IsSensitiveEnvKey(key string) bool {
	trimmed := strings.TrimSpace(key)
	if strings.EqualFold(trimmed, "PWD") || strings.EqualFold(trimmed, "OLDPWD") {
		return false
	}
	return IsSensitiveKey(trimmed)
}

func classifyKeySensitivity(key string) keySensitivity {
	tokens := tokenizeIdentifier(key)
	if len(tokens) == 0 {
		return keyNotSensitive
	}
	if len(tokens) >= 2 && (tokens[0] == "has" || tokens[0] == "is") {
		if matchSensitiveTokens(tokens[1:]) {
			return keyBoolPrefixedSensitive
		}
		return keyNotSensitive
	}
	if matchSensitiveTokens(tokens) {
		return keySensitive
	}
	return keyNotSensitive
}

// tokenizeIdentifier splits an identifier on non-alphanumeric separators (`_`, `-`, `.`, `/`, whitespace)
// and camelCase / acronym boundaries (`apiKey` -> `["api", "key"]`, `hasAPIKey` -> `["has", "api", "key"]`,
// `TLSPrivateKey` -> `["tls", "private", "key"]`), returning lowercase word tokens.
func tokenizeIdentifier(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	runes := []rune(s)
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}

	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 {
			prev := cur[len(cur)-1]
			if unicode.IsUpper(r) {
				if unicode.IsLower(prev) || unicode.IsDigit(prev) {
					// camelCase transition: "apiKey" or "oauth2Token"
					flush()
				} else if unicode.IsUpper(prev) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
					// Acronym->Pascal transition: "hasAPIKey" -> "has" | "API" | "Key",
					// "TLSPrivateKey" -> "TLS" | "Private" | "Key".
					flush()
				}
			}
		}
		cur = append(cur, r)
	}
	flush()
	return tokens
}

func matchSensitiveTokens(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}

	// 1. Direct token and compound-token checks.
	for i, tok := range tokens {
		switch tok {
		case "secret", "secrets",
			"password", "passwords", "passwd", "pwd",
			"credential", "credentials",
			"apikey", "apikeys",
			"authorization", "proxyauthorization",
			"cookie", "cookies", "setcookie",
			"bearer",
			"privatekey", "secretkey", "accesskey", "signingkey", "authkey", "clientkey", "masterkey",
			"sessionid":
			return true
		case "key", "keys":
			if i > 0 && isSensitiveKeyQualifier(tokens[i-1]) {
				return true
			}
		case "id":
			if i > 0 && tokens[i-1] == "session" {
				return true
			}
		}

		// Handle all-lowercase concatenated identifiers without delimiters (e.g. "openaiapikey",
		// "mysecret", "clientsecret", "authtoken", "refreshtoken", "bearertoken", "userpassword").
		if isConcatenatedSensitiveToken(tok) {
			return true
		}
	}

	// 2. Singular "token" at the end of a key name (e.g. "token", "auth_token", "refresh_token",
	//    "id_token", "bearer_token", "issue_token", "issuer_token", "CLAUDE_CODE_OAUTH_TOKEN"),
	//    excluding metric/count suffixes like "token_count" or plural "max_tokens".
	last := tokens[len(tokens)-1]
	if last == "token" {
		return true
	}

	return false
}

func isSensitiveKeyQualifier(q string) bool {
	switch q {
	case "api", "secret", "private", "priv", "access", "auth",
		"signing", "sign", "client", "master", "encryption", "enc",
		"hmac", "ssh", "tls", "ssl", "service", "account", "consumer",
		"developer", "provider", "openai", "anthropic", "claude", "codex",
		"webhook", "license", "session":
		return true
	}
	for _, suf := range []string{"api", "secret", "private", "priv", "access", "auth", "signing", "client", "master"} {
		if len(q) > len(suf) && strings.HasSuffix(q, suf) {
			return true
		}
	}
	return false
}

func isConcatenatedSensitiveToken(tok string) bool {
	for _, suffix := range []string{
		"apikey",
		"secretkey",
		"privatekey",
		"accesskey",
		"signingkey",
		"authkey",
		"clientkey",
		"masterkey",
		"secret",
		"secrets",
		"password",
		"passwords",
		"passwd",
		"credential",
		"credentials",
		"authtoken",
		"accesstoken",
		"refreshtoken",
		"idtoken",
		"bearertoken",
		"oauthtoken",
		"apitoken",
		"sessiontoken",
		"csrftoken",
		"jwttoken",
		"issuetoken",
		"issuertoken",
		"sessionid",
		"proxyauthorization",
		"setcookie",
	} {
		if len(tok) >= len(suffix) && strings.HasSuffix(tok, suffix) {
			return true
		}
	}
	return false
}

// ScrubJSON decodes a single JSON document (preserving uint64/float precision via json.Number),
// recursively redacts sensitive keys and string values (preserving boolean flags on `has_*` / `is_*`
// keys while scrubbing non-empty string values on `{"is_secret": "my-secret"}`), and re-encodes
// with HTML escaping disabled (`<HOME>` stays `<HOME>`).
func ScrubJSON(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	return ScrubJSONWithTransform(raw, indent, nil, secrets...)
}

// ScrubJSONBytes is an alias for ScrubJSON providing 1:1 signature compatibility with `ui.ScrubJSONBytes`.
func ScrubJSONBytes(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	return ScrubJSONWithTransform(raw, indent, nil, secrets...)
}

// ScrubJSONWithTransform performs `ScrubJSON` and additionally applies `transform` (such as
// `(*PathMasker).Mask`) to every non-redacted string value and object key.
func ScrubJSONWithTransform(raw []byte, indent bool, transform func(string) string, secrets ...string) ([]byte, bool, error) {
	val, ok := decodeSingleJSON(raw)
	if !ok {
		return nil, false, errors.New("invalid json")
	}
	orderedSecrets := normalizeSecrets(secrets)
	scrubbed := scrubJSONValueInternal(val, transform, orderedSecrets)
	encoded, err := marshalJSONNoEscape(scrubbed, indent)
	if err != nil {
		return nil, true, err
	}
	return encoded, true, nil
}

// ScrubJSONValue recursively scrubs an already-decoded JSON value (`map[string]any`, `[]any`, `string`, etc.).
func ScrubJSONValue(v any, transform func(string) string, secrets ...string) any {
	return scrubJSONValueInternal(v, transform, normalizeSecrets(secrets))
}

// ScrubJSONLLine scrubs a single JSONL log line, preserving valid single-line JSON structure
// when `line` is valid JSON and falling back to plain-text scrubbing + `transform` otherwise.
func ScrubJSONLLine(line []byte, transform func(string) string, secrets ...string) []byte {
	orderedSecrets := normalizeSecrets(secrets)
	if val, ok := decodeSingleJSON(line); ok {
		scrubbed := scrubJSONValueInternal(val, transform, orderedSecrets)
		if encoded, err := marshalJSONNoEscape(scrubbed, false); err == nil {
			return bytes.TrimRight(encoded, "\r\n")
		}
	}
	out := scrubTextWithOrderedSecrets(string(line), orderedSecrets)
	if transform != nil {
		out = transform(out)
	}
	return []byte(out)
}

func decodeSingleJSON(raw []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false
	}
	return val, true
}

func marshalJSONNoEscape(v any, indent bool) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func scrubJSONValueInternal(v any, transform func(string) string, orderedSecrets []string) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			outKey := k
			if transform != nil {
				outKey = transform(outKey)
			}
			switch classifyKeySensitivity(k) {
			case keySensitive:
				if val == nil {
					out[outKey] = nil
				} else if s, ok := val.(string); ok && s == "" {
					out[outKey] = ""
				} else {
					out[outKey] = RedactedPlaceholder
				}
				continue
			case keyBoolPrefixedSensitive:
				// Preserve boolean flags (`{"hasApiKey": true}`, `{"is_secret": false}`), nil,
				// empty string, and numeric 0/1 flags, while scrubbing non-empty string values
				// (`{"is_secret": "my-secret"}`) and complex non-boolean values!
				switch bv := val.(type) {
				case nil:
					out[outKey] = nil
				case bool:
					out[outKey] = bv
				case json.Number:
					if bv == "0" || bv == "1" {
						out[outKey] = bv
					} else {
						out[outKey] = RedactedPlaceholder
					}
				case float64:
					if bv == 0 || bv == 1 {
						out[outKey] = bv
					} else {
						out[outKey] = RedactedPlaceholder
					}
				case string:
					if bv == "" {
						out[outKey] = ""
					} else {
						out[outKey] = RedactedPlaceholder
					}
				default:
					out[outKey] = RedactedPlaceholder
				}
				continue
			}
			out[outKey] = scrubJSONValueInternal(val, transform, orderedSecrets)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, elem := range tv {
			out[i] = scrubJSONValueInternal(elem, transform, orderedSecrets)
		}
		return out
	case string:
		s := scrubTextWithOrderedSecrets(tv, orderedSecrets)
		if transform != nil {
			s = transform(s)
		}
		return s
	default:
		return v
	}
}
