package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const DefaultMaxDiagLogFiles = 5

var diagNowFn = time.Now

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
	safe := ScrubLogText(msg, secrets...)
	l.logPreScrubbed(level, safe)
}

func (l *DiagLogger) logPreScrubbed(level, scrubbedMsg string) {
	if l == nil {
		return
	}
	trimmed := strings.TrimSpace(scrubbedMsg)
	if trimmed == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return
	}
	entry := diagEntry{
		Time:  diagNowFn().UTC().Format(time.RFC3339),
		Level: level,
		Msg:   trimmed,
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
	_ = l.file.Sync()
	err := l.file.Close()
	l.file = nil
	return err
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
