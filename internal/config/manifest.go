package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/state"
	toml "github.com/pelletier/go-toml/v2"
)

const (
	BackupDirName     = "backup-agent-onboard"
	ManifestFile      = "manifest.json"
	ManifestSchemaV1  = 1
	ManifestSchemaV2  = 2
	PolicyOverwrite   = "overwrite"
	PolicySetIfAbsent = "set_if_absent"
	PolicyDeleted     = "deleted"
)

// ManagedEntry tracks a single managed field/section in a config file without ever
// storing plaintext credentials or original values in manifest.json.
type ManagedEntry struct {
	Path           string `json:"path"`
	Policy         string `json:"policy"`
	PreExisted     bool   `json:"pre_existed"`
	SectionCreated bool   `json:"section_created,omitempty"`
	WrittenSHA256  string `json:"written_sha256"`
}

// FileBackupRecord stores rollback and tamper-detection metadata for one backed-up file.
type FileBackupRecord struct {
	TargetPath      string         `json:"target_path,omitempty"`
	Private         bool           `json:"private,omitempty"`
	OriginalExisted bool           `json:"original_existed"`
	ManagedSHA256   string         `json:"managed_sha256"`
	ManagedEntries  []ManagedEntry `json:"managed_entries,omitempty"`
}

// UnmarshalJSON supports both v1/v2 "managed_sha256" and alias "last_written_file_sha256".
func (r *FileBackupRecord) UnmarshalJSON(data []byte) error {
	type rawRecord struct {
		TargetPath           string         `json:"target_path,omitempty"`
		Private              bool           `json:"private,omitempty"`
		OriginalExisted      bool           `json:"original_existed"`
		ManagedSHA256        string         `json:"managed_sha256"`
		LastWrittenFileSHA   string         `json:"last_written_file_sha256"`
		ManagedEntries       []ManagedEntry `json:"managed_entries,omitempty"`
	}
	var raw rawRecord
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	hash := raw.ManagedSHA256
	if hash == "" {
		hash = raw.LastWrittenFileSHA
	}
	*r = FileBackupRecord{
		TargetPath:      raw.TargetPath,
		Private:         raw.Private,
		OriginalExisted: raw.OriginalExisted,
		ManagedSHA256:   hash,
		ManagedEntries:  raw.ManagedEntries,
	}
	return nil
}

// BackupManifest is the shared v1/v2 backup manifest stored in backup-agent-onboard/manifest.json.
// Keys of Files MUST be flat backup filenames (no path separators or traversal).
type BackupManifest struct {
	SchemaVersion int                         `json:"schema_version"`
	Files         map[string]FileBackupRecord `json:"files"`
}

// ValidateBackupKey verifies that name is a safe flat filename for use inside backupDir.
func ValidateBackupKey(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed != name {
		return fmt.Errorf("无效的备份文件名：%q", name)
	}
	if trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `/\`) {
		return fmt.Errorf("备份文件名不允许包含路径分隔符或相对跳转：%q", name)
	}
	if filepath.Base(trimmed) != trimmed {
		return fmt.Errorf("备份文件名不合法：%q", name)
	}
	return nil
}

// ResolveTargetPath returns the actual target file path for a manifest entry.
// If rec.TargetPath is empty, it defaults to filepath.Join(home, backupKey).
func ResolveTargetPath(home, backupKey string, rec FileBackupRecord) (string, error) {
	if err := ValidateBackupKey(backupKey); err != nil {
		return "", err
	}
	if tp := strings.TrimSpace(rec.TargetPath); tp != "" {
		if !filepath.IsAbs(tp) {
			return "", fmt.Errorf("备份清单中 %s 的 target_path 必须为绝对路径：%q", backupKey, tp)
		}
		return filepath.Clean(tp), nil
	}
	if strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("无法解析 %s 的目标路径：配置目录为空", backupKey)
	}
	return filepath.Join(home, backupKey), nil
}

// ReadManifest reads and parses manifest.json from backupDir (compatible with schema v1 and v2).
func ReadManifest(backupDir string) (*BackupManifest, error) {
	data, err := os.ReadFile(filepath.Join(backupDir, ManifestFile))
	if err != nil {
		return nil, err
	}
	var m BackupManifest
	if err := json.Unmarshal(StripUTF8BOM(data), &m); err != nil {
		return nil, err
	}
	if m.SchemaVersion == 0 {
		m.SchemaVersion = ManifestSchemaV1
	}
	if m.Files == nil {
		m.Files = map[string]FileBackupRecord{}
	}
	for k := range m.Files {
		if err := ValidateBackupKey(k); err != nil {
			return nil, err
		}
	}
	return &m, nil
}

// WriteManifest validates and atomically writes manifest.json into backupDir.
func WriteManifest(backupDir string, m *BackupManifest) error {
	if m == nil {
		return errors.New("备份清单不能为空")
	}
	if m.SchemaVersion == 0 {
		m.SchemaVersion = ManifestSchemaV2
	}
	if m.Files == nil {
		m.Files = map[string]FileBackupRecord{}
	}
	for k := range m.Files {
		if err := ValidateBackupKey(k); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return fmt.Errorf("创建备份目录失败：%w", err)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("生成备份清单失败：%w", err)
	}
	data = append(data, '\n')
	return WriteFileAtomic(filepath.Join(backupDir, ManifestFile), data, 0o600)
}

// EnsureFileBackup saves the first-touch original snapshot of name inside backupDir.
// Repeated calls for a file already recorded in existing are no-ops so the true
// pre-onboarding state is preserved across repeated configure runs.
func EnsureFileBackup(backupDir string, existing *BackupManifest, name string, original []byte, existed, private bool) (string, error) {
	if err := ValidateBackupKey(name); err != nil {
		return "", err
	}
	if existing != nil {
		if _, alreadyBackedUp := existing.Files[name]; alreadyBackedUp {
			return "", nil
		}
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return "", fmt.Errorf("创建备份目录失败：%w", err)
	}
	if existed {
		target := filepath.Join(backupDir, name)
		if private {
			_, warn, err := WritePrivateFile(target, original, 0o600)
			if err != nil {
				return "", fmt.Errorf("备份 %s 失败：%w", name, err)
			}
			return warn, nil
		}
		if err := WriteFileAtomic(target, original, 0o600); err != nil {
			return "", fmt.Errorf("备份 %s 失败：%w", name, err)
		}
	}
	return "", nil
}

// ReadOptional reads path if present; returns (nil, false, nil) if it does not exist.
func ReadOptional(path string) ([]byte, bool, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		return b, true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, err
}

// StripUTF8BOM removes a leading UTF-8 BOM (EF BB BF) if present.
func StripUTF8BOM(b []byte) []byte {
	return bytes.TrimPrefix(b, utf8BOM)
}

// SHA256Hex returns the lowercase hexadecimal SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// CanonicalJSONSHA256 computes sha256(path + "\x00" + json.Marshal(val))
// so managed entries can detect drift without storing plaintext secrets.
func CanonicalJSONSHA256(path string, val any) (string, error) {
	encoded, err := json.Marshal(val)
	if err != nil {
		return "", fmt.Errorf("计算 %s 规范哈希失败：%w", path, err)
	}
	h := sha256.New()
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write(encoded)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// WriteFileAtomic atomically writes data to path with perm.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	return state.AtomicWriteFile(path, data, perm)
}

// WritePrivateFile atomically writes sensitive data with 0600 and Windows NTFS protected DACL.
func WritePrivateFile(path string, data []byte, perm os.FileMode) (bool, string, error) {
	return writePrivateFileWithReport(path, data, perm)
}

// RollbackFile reverts path to original bytes (or deletes it if it did not previously exist).
func RollbackFile(path string, original []byte, existed, private bool) {
	if existed {
		if private {
			_, _, _ = WritePrivateFile(path, original, 0o600)
		} else {
			_ = WriteFileAtomic(path, original, 0o600)
		}
	} else {
		_ = os.Remove(path)
	}
}

// AppendUniqueWarning appends warn to list unless it is empty or already present.
func AppendUniqueWarning(list []string, warn string) []string {
	if warn == "" {
		return list
	}
	for _, existing := range list {
		if existing == warn {
			return list
		}
	}
	return append(list, warn)
}

// ValidateTOML verifies that data (after stripping UTF-8 BOM) is syntactically valid TOML.
func ValidateTOML(data []byte) error {
	var doc map[string]any
	if err := toml.Unmarshal(StripUTF8BOM(data), &doc); err != nil {
		return fmt.Errorf("TOML 语法校验失败：%w", err)
	}
	return nil
}
