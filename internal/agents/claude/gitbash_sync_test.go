package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestClaudeWriterEnsureAndClearManagedGitBashPath(t *testing.T) {
	cfgHome := t.TempDir()
	w := NewClaudeWriter(cfgHome)

	managedGitDir := filepath.Join(t.TempDir(), "ao", "runtimes", "git")
	managedBash := filepath.Join(managedGitDir, "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(managedBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedBash, []byte("fake-bash"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed an existing configured settings.json without CLAUDE_CODE_GIT_BASH_PATH.
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-ant-sync-123456",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	// 1. Empty -> EnsureGitBashPath populates managed bash.exe.
	res1, err := w.EnsureGitBashPath(managedBash)
	if err != nil {
		t.Fatalf("EnsureGitBashPath(empty): %v", err)
	}
	if len(res1.WrittenPaths) == 0 {
		t.Fatalf("expected settings.json updated when CLAUDE_CODE_GIT_BASH_PATH was empty")
	}
	cur, err := w.ReadCurrent()
	if err != nil || cur.GitBashPath != managedBash {
		t.Fatalf("ReadCurrent GitBashPath = %q, want %q (err=%v)", cur.GitBashPath, managedBash, err)
	}

	// 2. Valid existing custom path -> EnsureGitBashPath MUST NOT overwrite it.
	customBash := filepath.Join(t.TempDir(), "custom-git", "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(customBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customBash, []byte("custom-bash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(config.WriteOptions{
		BaseURL:     "https://gw.example.com",
		APIKey:      "sk-ant-sync-123456",
		Model:       "claude-sonnet-4-5",
		GitBashPath: customBash,
	}); err != nil {
		t.Fatalf("Write(custom): %v", err)
	}
	resKeep, err := w.EnsureGitBashPath(managedBash)
	if err != nil {
		t.Fatalf("EnsureGitBashPath(custom valid): %v", err)
	}
	if len(resKeep.WrittenPaths) != 0 {
		t.Fatalf("must not overwrite valid custom GitBashPath, wrote %v", resKeep.WrittenPaths)
	}
	// ClearManagedGitBashPath must ALSO leave custom path untouched.
	resNoClear, err := w.ClearManagedGitBashPath(managedGitDir)
	if err != nil {
		t.Fatalf("ClearManagedGitBashPath(custom): %v", err)
	}
	if len(resNoClear.WrittenPaths) != 0 {
		t.Fatalf("must not clear custom GitBashPath outside managedGitDir")
	}

	// 3. Stale/deleted custom path -> EnsureGitBashPath overwrites with managedBash.
	_ = os.Remove(customBash)
	resOverwrite, err := w.EnsureGitBashPath(managedBash)
	if err != nil {
		t.Fatalf("EnsureGitBashPath(stale): %v", err)
	}
	if len(resOverwrite.WrittenPaths) == 0 {
		t.Fatalf("expected stale GitBashPath overwritten with managedBash")
	}
	cur, err = w.ReadCurrent()
	if err != nil || cur.GitBashPath != managedBash {
		t.Fatalf("ReadCurrent after stale overwrite = %q, want %q", cur.GitBashPath, managedBash)
	}

	// 4. ClearManagedGitBashPath removes dangling path pointing into managedGitDir.
	resCleared, err := w.ClearManagedGitBashPath(managedGitDir)
	if err != nil {
		t.Fatalf("ClearManagedGitBashPath(managed): %v", err)
	}
	if len(resCleared.WrittenPaths) == 0 {
		t.Fatalf("expected managed GitBashPath cleared")
	}
	cur, err = w.ReadCurrent()
	if err != nil || cur.GitBashPath != "" {
		t.Fatalf("expected empty GitBashPath after clear, got %q (err=%v)", cur.GitBashPath, err)
	}
}
