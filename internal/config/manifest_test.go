package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestV1AndV2CompatibilityAndPathSafety(t *testing.T) {
	backupDir := filepath.Join(t.TempDir(), BackupDirName)
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Legacy manifest v1 loads cleanly with UTF-8 BOM.
	v1JSON := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{
  "schema_version": 1,
  "files": {
    "config.toml": {
      "original_existed": true,
      "managed_sha256": "abc123"
    }
  }
}
`)...)
	if err := os.WriteFile(filepath.Join(backupDir, ManifestFile), v1JSON, 0o600); err != nil {
		t.Fatal(err)
	}

	m1, err := ReadManifest(backupDir)
	if err != nil {
		t.Fatalf("ReadManifest v1: %v", err)
	}
	if m1.SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d, want 1", m1.SchemaVersion)
	}
	rec, ok := m1.Files["config.toml"]
	if !ok || !rec.OriginalExisted || rec.ManagedSHA256 != "abc123" {
		t.Fatalf("unexpected v1 record: %+v", rec)
	}

	// 2. Alias last_written_file_sha256 is accepted on unmarshal.
	aliasJSON := `{"schema_version":2,"files":{".claude.json":{"target_path":"/tmp/.claude.json","private":true,"original_existed":false,"last_written_file_sha256":"def456"}}}`
	if err := os.WriteFile(filepath.Join(backupDir, ManifestFile), []byte(aliasJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	mAlias, err := ReadManifest(backupDir)
	if err != nil {
		t.Fatalf("ReadManifest alias: %v", err)
	}
	if got := mAlias.Files[".claude.json"].ManagedSHA256; got != "def456" {
		t.Fatalf("ManagedSHA256 = %q, want def456", got)
	}

	// 3. v2 WriteManifest + ReadManifest round-trip with TargetPath, Private, ManagedEntries.
	home := filepath.Join(t.TempDir(), "claude-home")
	outerTarget := filepath.Join(filepath.Dir(home), ".claude.json")
	secret := "sk-never-in-manifest-999999"
	hash, err := CanonicalJSONSHA256("env.ANTHROPIC_AUTH_TOKEN", secret)
	if err != nil {
		t.Fatalf("CanonicalJSONSHA256: %v", err)
	}
	m2 := &BackupManifest{
		SchemaVersion: ManifestSchemaV2,
		Files: map[string]FileBackupRecord{
			"settings.json": {
				Private:         true,
				OriginalExisted: false,
				ManagedSHA256:   SHA256Hex([]byte("settings")),
				ManagedEntries: []ManagedEntry{
					{
						Path:           "env.ANTHROPIC_AUTH_TOKEN",
						Policy:         PolicyOverwrite,
						PreExisted:     false,
						SectionCreated: true,
						WrittenSHA256:  hash,
					},
				},
			},
			".claude.json": {
				TargetPath:      outerTarget,
				Private:         true,
				OriginalExisted: true,
				ManagedSHA256:   SHA256Hex([]byte("claude")),
			},
		},
	}
	if err := WriteManifest(backupDir, m2); err != nil {
		t.Fatalf("WriteManifest: %v", err)
	}
	rawBytes, err := os.ReadFile(filepath.Join(backupDir, ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawBytes), secret) {
		t.Fatalf("manifest.json must never contain plaintext secrets")
	}

	gotM2, err := ReadManifest(backupDir)
	if err != nil {
		t.Fatalf("ReadManifest v2: %v", err)
	}
	if gotM2.SchemaVersion != ManifestSchemaV2 {
		t.Fatalf("SchemaVersion = %d, want 2", gotM2.SchemaVersion)
	}
	tp1, err := ResolveTargetPath(home, "settings.json", gotM2.Files["settings.json"])
	if err != nil || tp1 != filepath.Join(home, "settings.json") {
		t.Fatalf("ResolveTargetPath default = (%q, %v)", tp1, err)
	}
	tp2, err := ResolveTargetPath(home, ".claude.json", gotM2.Files[".claude.json"])
	if err != nil || tp2 != filepath.Clean(outerTarget) {
		t.Fatalf("ResolveTargetPath explicit = (%q, %v), want %q", tp2, err, outerTarget)
	}

	// 4. Reject path traversal backup keys and relative TargetPath.
	for _, bad := range []string{"", ".", "..", "../escape.json", `sub\file.json`, "sub/file.json", " settings.json "} {
		if err := ValidateBackupKey(bad); err == nil {
			t.Fatalf("expected ValidateBackupKey(%q) to fail", bad)
		}
	}
	for _, relTarget := range []string{"../.claude.json", "relative/.claude.json", ".claude.json"} {
		if _, err := ResolveTargetPath(home, ".claude.json", FileBackupRecord{TargetPath: relTarget}); err == nil {
			t.Fatalf("expected ResolveTargetPath to reject relative target_path %q", relTarget)
		}
	}
}

func TestEnsureFileBackupPreservesFirstOriginalSnapshot(t *testing.T) {
	backupDir := filepath.Join(t.TempDir(), BackupDirName)
	orig := []byte(`{"original":true}`)
	if _, err := EnsureFileBackup(backupDir, nil, "settings.json", orig, true, true); err != nil {
		t.Fatalf("first EnsureFileBackup: %v", err)
	}

	existing := &BackupManifest{
		SchemaVersion: ManifestSchemaV2,
		Files: map[string]FileBackupRecord{
			"settings.json": {OriginalExisted: true},
		},
	}
	if _, err := EnsureFileBackup(backupDir, existing, "settings.json", []byte(`{"second":true}`), true, true); err != nil {
		t.Fatalf("second EnsureFileBackup: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(backupDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(orig) {
		t.Fatalf("backup overwritten: got %q, want %q", string(got), string(orig))
	}
}

func TestValidateTOML(t *testing.T) {
	valid := append([]byte{0xEF, 0xBB, 0xBF}, []byte("model = \"gpt-5-codex\"\n[windows]\nsandbox = \"unelevated\"\n")...)
	if err := ValidateTOML(valid); err != nil {
		t.Fatalf("expected valid TOML to pass: %v", err)
	}
	if err := ValidateTOML([]byte("model = \"unterminated\n")); err == nil {
		t.Fatalf("expected invalid TOML to fail")
	}
}
