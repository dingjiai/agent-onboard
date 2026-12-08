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

var diagNowFn = time.Now

const sensitiveKeyPattern = `[A-Za-z0-9_-]*(?:api[_-]?key|apikey|password|passwd|secret|token|private[_-]?key|session[_-]?id)|(?:proxy[_-])?authorization|(?:set[_-])?cookie`

var (
	// URL embedded credentials: scheme://user:pass@host -> scheme://***@host.
	// Handles email usernames (alice@corp.com:pass@proxy) and AD DOMAIN\user / JSON DOMAIN\\user
	// while stopping at '/' so scoped npm URLs (https://registry.npmmirror.com/@openai/codex) stay intact.
	reURLUserInfo = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)((?:[^/\s"'` + "`" + `?#\\]|\\[^"'\s])+)@`)
	// Authorization / Proxy-Authorization header or KV with explicit auth scheme (runs before reAuthSchemeToken).
	reAuthHeaderScheme = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:\\"|["'])?(?:proxy[_-])?authorization(?:\\"|["'])?\s*[:=]\s*(?:\\"|["'])?(?:Bearer|Basic|Token|Api-?Key|NTLM|Negotiate)\s+)([^\s"'` + "`" + `\\,;&)}{]+)`)
	// Standalone authorization schemes: strictly Bearer / Basic (never standalone Token / Api-Key).
	// Excludes \ and " so JSON escapes like \" are never eaten.
	reAuthSchemeToken = regexp.MustCompile(`(?i)\b((?:Bearer|Basic)\s+)([^\s"'` + "`" + `\\,;&)}]+)`)
	// OpenAI / provider sk-... keys (including sk-proj-..., sk-ant-...).
	reSKToken = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	// URL query string credentials (?api_key=..., &token=...). Key is gated by IsSensitiveKey.
	reQuerySecret = regexp.MustCompile(`(?i)([?&])(` + sensitiveKeyPattern + `)(=)([^&\s#"'` + "`" + `\\]+)`)
	// JSON-escaped quoted KV: \"api_key\": \"value\" or api_key = \"value\" (supports escaped quotes/backslashes).
	reJSONEscapedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:\\")?)(` + sensitiveKeyPattern + `)((?:\\")?\s*[:=]\s*\\")((?:[^"\\]|\\\\\\\\|\\\\\\"|\\\\[^"\\]|\\[^"\\])+)(\\")`)
	// Double-quoted JSON/TOML/KV: "api_key": "value" or api_key = "value" (supports escaped quotes/backslashes).
	reDoubleQuotedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?)(` + sensitiveKeyPattern + `)(["']?\s*[:=]\s*")((?:[^"\\]|\\.)+)(")`)
	// Single-quoted TOML/KV: 'api_key': 'value' or api_key = 'value' (supports escaped quotes/backslashes).
	reSingleQuotedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])["']?)(` + sensitiveKeyPattern + `)(["']?\s*[:=]\s*')((?:[^'\\]|\\.)+)(')`)
	// Unquoted Digest auth header (runs after quoted KV rules; handles RFC k=v params and JSON-escaped quotes).
	reUnquotedDigest = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:proxy[_-])?authorization\s*[:=]\s*digest\s+)((?:(?:[A-Za-z0-9_.-]+\s*=\s*(?:"(?:[^"\\\r\n]|\\.)*"|\\"(?:[^"\\\r\n]|\\\\\\"|\\\\\\\\|\\\\[^"\\]|\\[^"\\])*\\"|[^\s,;\r\n"'}\\]+)(?:\s*,\s*)?)+|[^\s"'` + "`" + `\\,;&)}{]+))`)
	// Unquoted Cookie / Set-Cookie header (runs after quoted KV rules; covers multi-cookie values).
	reUnquotedCookie = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-])(?:set[_-])?cookie\s*:\s*)([^\r\n"'` + "`" + `\\}{]+)`)
	// Unquoted KV / HTTP header: api_key=value or X-API-Key: value. Key is gated by IsSensitiveKey.
	reUnquotedKV = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_\\-]))(` + sensitiveKeyPattern + `)(\s*[:=]\s*)([^\s"'` + "`" + `\\,;&)}{]+)`)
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
	name := fmt.Sprintf("run-%s-%d.jsonl", diagNowFn().Format("20060102-150405"), os.Getpid())
	fullPath := filepath.Join(logDir, name)
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	pruneOldDiagLogs(logDir, maxFiles, name)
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
		Time:  diagNowFn().UTC().Format(time.RFC3339),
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
	out = reAuthHeaderScheme.ReplaceAllString(out, "${1}[已脱敏]")
	out = reAuthSchemeToken.ReplaceAllString(out, "${1}[已脱敏]")
	out = reSKToken.ReplaceAllString(out, "[已脱敏]")
	out = replaceQuerySecret(reQuerySecret, out)
	out = replaceQuotedKV(reJSONEscapedKV, out)
	out = replaceQuotedKV(reDoubleQuotedKV, out)
	out = replaceQuotedKV(reSingleQuotedKV, out)
	out = reUnquotedDigest.ReplaceAllString(out, "${1}[已脱敏]")
	out = reUnquotedCookie.ReplaceAllString(out, "${1}[已脱敏]")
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
	for _, envKey := range []string{
		"AGENT_ONBOARD_API_KEY",
		"OPENAI_API_KEY",
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_AUTH_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN",
	} {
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
	switch strings.ToLower(v) {
	case "bearer [已脱敏]", "basic [已脱敏]", "token [已脱敏]",
		"apikey [已脱敏]", "api-key [已脱敏]",
		"ntlm [已脱敏]", "negotiate [已脱敏]", "digest [已脱敏]":
		return true
	}
	return false
}

func replaceQuerySecret(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) != 5 {
			return match
		}
		if !IsSensitiveKey(sub[2]) {
			return match
		}
		return sub[1] + sub[2] + sub[3] + "[已脱敏]"
	})
}

func replaceQuotedKV(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) != 6 {
			return match
		}
		if !IsSensitiveKey(sub[2]) || isAlreadyRedactedValue(sub[4]) {
			return match
		}
		return sub[1] + sub[2] + sub[3] + "[已脱敏]" + sub[5]
	})
}

func replaceUnquotedKV(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) != 5 {
			return match
		}
		if !IsSensitiveKey(sub[2]) {
			return match
		}
		val := strings.TrimSpace(sub[4])
		lower := strings.ToLower(val)
		switch lower {
		case "", "bearer", "basic", "token", "apikey", "api-key", "ntlm", "negotiate", "digest", "true", "false", "null", "[已脱敏]":
			return match
		}
		return sub[1] + sub[2] + sub[3] + "[已脱敏]"
	})
}

func pruneOldDiagLogs(logDir string, maxFiles int, keepName string) {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return
	}
	type logFile struct {
		name    string
		modTime time.Time
	}
	var candidates []logFile
	total := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if !strings.HasPrefix(n, "run-") || !strings.HasSuffix(n, ".jsonl") {
			continue
		}
		total++
		if n == keepName {
			continue
		}
		var modTime time.Time
		if info, err := e.Info(); err == nil {
			modTime = info.ModTime()
		}
		candidates = append(candidates, logFile{name: n, modTime: modTime})
	}
	excess := total - maxFiles
	if excess <= 0 {
		return
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.Before(candidates[j].modTime)
		}
		return candidates[i].name < candidates[j].name
	})
	if excess > len(candidates) {
		excess = len(candidates)
	}
	for _, old := range candidates[:excess] {
		_ = os.Remove(filepath.Join(logDir, old.name))
	}
}
