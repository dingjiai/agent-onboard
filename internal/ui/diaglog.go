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
	reBearerToken = regexp.MustCompile(`(?i)(Bearer\s+)[^\s"'` + "`" + `]+`)
	reSKToken     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`)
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

// ScrubLogText applies explicit secret redaction plus defensive pattern scrubbing
// for Bearer tokens and sk-... API keys so logs never contain plaintext credentials.
func ScrubLogText(text string, secrets ...string) string {
	out := Redact(text, secrets...)
	out = reBearerToken.ReplaceAllString(out, "${1}[已脱敏]")
	out = reSKToken.ReplaceAllString(out, "[已脱敏]")
	return out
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
