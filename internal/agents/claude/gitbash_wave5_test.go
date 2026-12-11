package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/install"
)

func TestWave5DetectGitBashRejectsWSLSystem32AndFindsManagedPortableGit(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app-home")

	// Create fake Windows\System32\bash.exe (WSL launcher shim) -> MUST be rejected!
	wslShim := filepath.Join(root, "Windows", "System32", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(wslShim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wslShim, []byte("wsl-shim"), 0o755); err != nil {
		t.Fatal(err)
	}

	getenv := func(k string) string {
		if k == "CLAUDE_CODE_GIT_BASH_PATH" {
			return wslShim
		}
		return ""
	}
	noGitOnPath := func(string) (string, error) { return "", os.ErrNotExist }

	if got, ok := detectGitBashInWith(appHome, getenv, noGitOnPath, os.Stat); ok {
		t.Fatalf("expected System32 WSL bash.exe shim rejected, got %q", got)
	}

	// Now populate managed <AppHome>/runtimes/git/bin/bash.exe -> MUST be discovered!
	managedBash := install.GitBashPath(appHome)
	if err := os.MkdirAll(filepath.Dir(managedBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedBash, []byte("portable-git-bash"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, ok := detectGitBashInWith(appHome, getenv, noGitOnPath, os.Stat)
	if !ok || got != managedBash {
		t.Fatalf("DetectGitBashIn = (%q, %v), want (%q, true)", got, ok, managedBash)
	}
}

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
