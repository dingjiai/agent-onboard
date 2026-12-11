package claude

import (
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestClaudeWriterNeverWritesGitBashPath(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)

	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.anthropic.com/v1",
		APIKey:   "sk-ant-gitbash-path-1234567890",
		Model:    "claude-sonnet-4-5",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.GitBashPath != "" {
		t.Fatalf("ClaudeWriter.Write must not write CLAUDE_CODE_GIT_BASH_PATH, got %q", cur.GitBashPath)
	}
	if cur.BaseURL != "https://api.anthropic.com/v1" {
		t.Fatalf("ClaudeWriter.Write must preserve BaseURL verbatim, got %q", cur.BaseURL)
	}
}
