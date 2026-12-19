package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/redact"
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

func NewDiagLogger(logDir string, maxFiles int) (*DiagLogger, error) {
	if strings.TrimSpace(logDir) == "" {
		return nil, fmt.Errorf("log directory is empty")
	}
	if maxFiles <= 0 {
		maxFiles = DefaultMaxDiagLogFiles
	}
	if info, err := os.Lstat(logDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("log directory %s is not a regular directory", logDir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("run-%s-%d.jsonl", diagNowFn().Format("20060102-150405"), os.Getpid())
	fullPath := filepath.Join(logDir, name)
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, lErr := os.Lstat(fullPath)
		if lErr != nil {
			return nil, lErr
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("diagnostic log path %s is not a regular file", fullPath)
		}
		f, err = os.OpenFile(fullPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, err
		}
		if cErr := f.Chmod(0o600); cErr != nil {
			_ = f.Close()
			return nil, cErr
		}
	}
	pruneOldDiagLogs(logDir, maxFiles, name)
	return &DiagLogger{path: fullPath, file: f}, nil
}

func (l *DiagLogger) Path() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.path
}

func (l *DiagLogger) Log(level, msg string, secrets ...string) {
	if l != nil {
		l.logPreScrubbed(level, redact.ScrubLogText(msg, secrets...))
	}
}

func (l *DiagLogger) logPreScrubbed(level, scrubbedMsg string) {
	trimmed := strings.TrimSpace(scrubbedMsg)
	if l == nil || trimmed == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return
	}
	if b, err := json.Marshal(diagEntry{Time: diagNowFn().UTC().Format(time.RFC3339), Level: level, Msg: trimmed}); err == nil {
		_, _ = l.file.Write(append(b, '\n'))
	}
}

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
	var cands []logFile
	total := 0
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, "run-") || !strings.HasSuffix(n, ".jsonl") {
			continue
		}
		total++
		if n == keepName {
			continue
		}
		var mt time.Time
		if info, err := e.Info(); err == nil {
			mt = info.ModTime()
		}
		cands = append(cands, logFile{name: n, modTime: mt})
	}
	excess := min(total-maxFiles, len(cands))
	if excess <= 0 {
		return
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].modTime.Equal(cands[j].modTime) {
			return cands[i].modTime.Before(cands[j].modTime)
		}
		return cands[i].name < cands[j].name
	})
	for _, old := range cands[:excess] {
		_ = os.Remove(filepath.Join(logDir, old.name))
	}
}
