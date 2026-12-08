package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const DefaultMaxDiagLogFiles = 5

var (
	// URL embedded credentials: scheme://user:pass@host -> scheme://***@host
	reURLUserInfo = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)([^/\s@"'` + "`" + `\\?#]+)@`)
	// Authorization schemes: Bearer <tok> / Basic <tok>. Excludes \ and " so JSON escapes like \" are never eaten.
	reAuthSchemeToken = regexp.MustCompile(`(?i)\b((?:Bearer|Basic)\s+)([^\s"'` + "`" + `\\,;&)}]+)`)
	// OpenAI / provider sk-... keys (including sk-proj-...).
	reSKToken = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	// URL query string credentials (?api_key=..., &token=...). Excludes \ and quotes.
	reQuerySecret = regexp.MustCompile(`(?i)([?&](?:api_key|apikey|openai_api_key|anthropic_api_key|anthropic_auth_token|authorization|x-api-key|access_token|refresh_token|auth_token|client_secret|token|secret|password)=)([^&\s#"'` + "`" + `\\]+)`)
	// JSON-escaped quoted KV: \"api_key\": \"value\" or api_key = \"value\"
	reJSONEscapedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\])(?:\\")?(?:api_key|apikey|openai_api_key|anthropic_api_key|anthropic_auth_token|authorization|x-api-key|access_token|refresh_token|auth_token|client_secret|token|secret|password)(?:\\")?\s*[:=]\s*\\")([^"\\]+)(\\")`)
	// Double-quoted JSON/TOML/KV: "api_key": "value" or api_key = "value"
	reDoubleQuotedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\])["']?(?:api_key|apikey|openai_api_key|anthropic_api_key|anthropic_auth_token|authorization|x-api-key|access_token|refresh_token|auth_token|client_secret|token|secret|password)["']?\s*[:=]\s*")([^"\\]+)(")`)
	// Single-quoted TOML/KV: 'api_key': 'value' or api_key = 'value'
	reSingleQuotedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\])["']?(?:api_key|apikey|openai_api_key|anthropic_api_key|anthropic_auth_token|authorization|x-api-key|access_token|refresh_token|auth_token|client_secret|token|secret|password)["']?\s*[:=]\s*')([^'\\]+)(')`)
	// Unquoted KV / HTTP header: api_key=value or X-API-Key: value (including right after quotes in strings like {"msg":"api_key=val"})
	reUnquotedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\])(?:api_key|apikey|openai_api_key|anthropic_api_key|anthropic_auth_token|authorization|x-api-key|access_token|refresh_token|auth_token|client_secret|token|secret|password)\s*[:=]\s*)([^\s"'` + "`" + `\\,;&)}{]+)`)
)

// DiagLogger writes redacted JSONL diagnostic events for post-failure troubleshooting.
type DiagLogger struct {
	mu   sync.Mutex
	path string
	file *os.File
}

type diagEntry struct {
	Time  string `json:"ts"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

// NewDiagLogger opens a new per-run JSONL log in logDir and prunes old logs beyond maxFiles.
func NewDiagLogger(logDir string, maxFiles int) (*DiagLogger, error) {
	if strings.TrimSpace(logDir) == "" {
		return nil, fmt.Errorf("log directory is empty")
	}
	if maxFiles <= 0 {
		maxFiles = DefaultMaxDiagLogFiles
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("run-%s-%d.jsonl", time.Now().UTC().Format("20060102-150405"), os.Getpid())
	fullPath := filepath.Join(logDir, name)
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	pruneOldDiagLogs(logDir, maxFiles)
	return &DiagLogger{path: fullPath, file: f}, nil
}

// Path returns the full filesystem path to the active JSONL diagnostic log.
func (l *DiagLogger) Path() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.path
}

// Log writes one strictly redacted JSONL entry.
func (l *DiagLogger) Log(level, msg string, secrets ...string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return
	}
	safe := ScrubLogText(msg, secrets...)
	entry := diagEntry{
		Time:  time.Now().UTC().Format(time.RFC3339),
		Level: level,
		Msg:   strings.TrimSpace(safe),
	}
	if entry.Msg == "" {
		return
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_, _ = l.file.Write(append(b, '\n'))
}

// Sync flushes the underlying log file to disk. It is a no-op if l is nil or closed.
func (l *DiagLogger) Sync() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	return l.file.Sync()
}

// Close flushes and closes the underlying log file handle.
func (l *DiagLogger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

// ScrubLogText applies explicit and environment secret redaction plus defensive pattern
// scrubbing for URL userinfo, Bearer/Basic tokens, sk-... API keys, query secrets, and
// common KV/JSON/TOML secret keys so logs never contain plaintext credentials while
// preserving JSON escape sequences such as \".
func ScrubLogText(text string, secrets ...string) string {
	out := Redact(text, collectSecrets(secrets)...)
	out = reURLUserInfo.ReplaceAllString(out, "${1}***@")
	out = reAuthSchemeToken.ReplaceAllString(out, "${1}[已脱敏]")
	out = reSKToken.ReplaceAllString(out, "[已脱敏]")
	out = reQuerySecret.ReplaceAllString(out, "${1}[已脱敏]")
	out = replaceQuotedKV(reJSONEscapedKV, out)
	out = replaceQuotedKV(reDoubleQuotedKV, out)
	out = replaceQuotedKV(reSingleQuotedKV, out)
	out = replaceUnquotedKV(reUnquotedKV, out)
	return out
}

func collectSecrets(explicit []string) []string {
	var all []string
	for _, s := range explicit {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			all = append(all, trimmed)
		}
	}
	for _, envKey := range []string{"AGENT_ONBOARD_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(envKey)); len(v) >= 6 {
			all = append(all, v)
		}
	}
	if len(all) > 1 {
		sort.Slice(all, func(i, j int) bool {
			return len(all[i]) > len(all[j])
		})
	}
	return all
}

func isAlreadyRedactedValue(val string) bool {
	v := strings.TrimSpace(val)
	if v == "[已脱敏]" {
		return true
	}
	lower := strings.ToLower(v)
	return lower == "bearer [已脱敏]" || lower == "basic [已脱敏]"
}

func replaceQuotedKV(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) != 4 {
			return match
		}
		if isAlreadyRedactedValue(sub[2]) {
			return match
		}
		return sub[1] + "[已脱敏]" + sub[3]
	})
}

func replaceUnquotedKV(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) != 3 {
			return match
		}
		val := strings.TrimSpace(sub[2])
		lower := strings.ToLower(val)
		switch lower {
		case "", "bearer", "basic", "true", "false", "null", "[已脱敏]":
			return match
		}
		return sub[1] + "[已脱敏]"
	})
}

func pruneOldDiagLogs(logDir string, maxFiles int) {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if strings.HasPrefix(n, "run-") && strings.HasSuffix(n, ".jsonl") {
			names = append(names, n)
		}
	}
	if len(names) <= maxFiles {
		return
	}
	sort.Strings(names)
	for _, old := range names[:len(names)-maxFiles] {
		_ = os.Remove(filepath.Join(logDir, old))
	}
}
