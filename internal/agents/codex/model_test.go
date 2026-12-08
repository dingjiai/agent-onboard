package codex

import (
	"testing"
)

func TestSelectDefaultCodexModel(t *testing.T) {
	models := []string{
		"text-embedding-3-large",
		"gpt-4o",
		"gpt-5-mini",
		"gpt-5.4-codex",
		"gpt-5-codex",
		"whisper-1",
	}
	if got := SelectDefaultCodexModel(models); got != "gpt-5.4-codex" {
		t.Fatalf("got %q, want gpt-5.4-codex", got)
	}

	if got := SelectDefaultCodexModel([]string{"text-embedding-3-small", "dall-e-3"}); got != "" {
		t.Fatalf("expected empty for non-coding models, got %q", got)
	}
	if got := SelectDefaultCodexModel([]string{"gpt-4.1", "gpt-5.2"}); got != "gpt-5.2" {
		t.Fatalf("got %q, want gpt-5.2", got)
	}
	if got := SelectDefaultCodexModel([]string{"o3-mini", "gpt-5-codex-mini", "gpt-5-codex"}); got != "gpt-5-codex" {
		t.Fatalf("got %q, want gpt-5-codex", got)
	}
	if got := SelectDefaultCodexModel([]string{"gpt-5.3-codex", "gpt-5.4-codex", "gpt-5.4", "gpt-5.4-mini"}); got != "gpt-5.4" {
		t.Fatalf("got %q, want gpt-5.4", got)
	}
}
