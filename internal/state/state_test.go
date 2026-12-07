package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSaveAndHelpers(t *testing.T) {
	dir := t.TempDir()
	s, err := Load(dir, "0.1.0")
	if err != nil {
		t.Fatalf("Load empty: %v", err)
	}
	if s.ToolVersion != "0.1.0" {
		t.Fatalf("ToolVersion = %q", s.ToolVersion)
	}

	s.MarkStep("doctor")
	s.MarkStep("doctor")
	s.ManagedNodeDir = filepath.Join(dir, "node")
	s.AddPathEntry(filepath.Join(dir, "node"))
	s.AddPathEntry(filepath.Join(dir, "node"))
	s.ConfigBackups["codex"] = filepath.Join(dir, "backup")

	if err := Save(dir, s); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := Load(dir, "0.1.0")
	if err != nil {
		t.Fatalf("Load saved: %v", err)
	}
	if !loaded.HasStep("doctor") || len(loaded.CompletedSteps) != 1 {
		t.Fatalf("CompletedSteps = %v", loaded.CompletedSteps)
	}
	if len(loaded.AddedPathEntries) != 1 {
		t.Fatalf("AddedPathEntries = %v", loaded.AddedPathEntries)
	}
	if loaded.ConfigBackups["codex"] == "" {
		t.Fatalf("ConfigBackups missing codex")
	}
}

func TestAtomicWriteFileReplacesExisting(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sample.txt")

	if err := AtomicWriteFile(target, []byte("v1"), 0o600); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := AtomicWriteFile(target, []byte("v2"), 0o600); err != nil {
		t.Fatalf("second write: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "v2" {
		t.Fatalf("got %q, want v2", string(got))
	}
}
