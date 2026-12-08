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
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
	toml "github.com/pelletier/go-toml/v2"
)

var (
	utf8BOM    = []byte{0xEF, 0xBB, 0xBF}
	utf16LEBOM = []byte{0xFF, 0xFE}
	utf16BEBOM = []byte{0xFE, 0xFF}
)

// writePrivateFileWithReport is a package seam defaulting to fsutil.AtomicWritePrivateFileWithReport.
var writePrivateFileWithReport = func(path string, data []byte, perm os.FileMode) (bool, string, error) {
	rep, err := fsutil.AtomicWritePrivateFileWithReport(path, data, perm)
	return rep.Hardened, rep.Warning, err
}

// SetPrivateFileWriterForTest temporarily overrides WritePrivateFile for isolated fault/degradation tests
// and returns a restore function to reinstate the previous implementation.
func SetPrivateFileWriterForTest(fn func(path string, data []byte, perm os.FileMode) (bool, string, error)) func() {
	prev := writePrivateFileWithReport
	writePrivateFileWithReport = fn
	return func() {
		writePrivateFileWithReport = prev
	}
}

const (
	BackupDirName     = "backup-agent-onboard"
	ManifestFile      = "manifest.json"
	ManifestSchemaV1  = 1
	ManifestSchemaV2  = 2
	PolicyOverwrite   = "overwrite"
	PolicySetIfAbsent = "set_if_absent"
)

// TargetScope constrains where a backed-up configuration file lives without persisting
// fragile or spoofable arbitrary absolute paths in new v2 manifests.
type TargetScope string

const (
	// ScopeConfigHome resolves to <configHome>/<backupKey> (the default scope when omitted).
	ScopeConfigHome TargetScope = "config_home"
	// ScopeUserHome resolves to <userHome>/<backupKey> (strictly permitted for sibling ~/.claude.json).
	ScopeUserHome TargetScope = "user_home"
)

const claudeSiblingStateKey = ".claude.json"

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
	TargetScope     TargetScope    `json:"target_scope,omitempty"`
	TargetPath      string         `json:"target_path,omitempty"` // Legacy v0.1.2-v0.1.4 read-only compatibility; NEVER emitted in new v2 writes.
	Private         bool           `json:"private,omitempty"`
	OriginalExisted bool           `json:"original_existed"`
	ManagedSHA256   string         `json:"managed_sha256"`
	ManagedEntries  []ManagedEntry `json:"managed_entries,omitempty"`
}

// UnmarshalJSON supports both v1/v2 "managed_sha256" and alias "last_written_file_sha256".
func (r *FileBackupRecord) UnmarshalJSON(data []byte) error {
	type rawRecord struct {
		TargetScope        TargetScope    `json:"target_scope,omitempty"`
		TargetPath         string         `json:"target_path,omitempty"`
		Private            bool           `json:"private,omitempty"`
		OriginalExisted    bool           `json:"original_existed"`
		ManagedSHA256      string         `json:"managed_sha256"`
		LastWrittenFileSHA string         `json:"last_written_file_sha256"`
		ManagedEntries     []ManagedEntry `json:"managed_entries,omitempty"`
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
		TargetScope:     raw.TargetScope,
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
	if trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `/\`) || strings.ContainsRune(trimmed, 0) {
		return fmt.Errorf("备份文件名不允许包含路径分隔符或相对跳转：%q", name)
	}
	if filepath.Base(trimmed) != trimmed {
		return fmt.Errorf("备份文件名不合法：%q", name)
	}
	return nil
}

// VerifySafeTargetFile ensures targetPath is not an existing symlink, irregular file, or directory.
func VerifySafeTargetFile(targetPath string) error {
	if strings.TrimSpace(targetPath) == "" {
		return errors.New("目标文件路径不能为空")
	}
	info, err := os.Lstat(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("检查目标文件元数据失败 %q：%w", targetPath, err)
	}
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return fmt.Errorf("安全边界：拒绝操作符号链接或非常规目标文件 %q", targetPath)
	}
	if info.IsDir() {
		return fmt.Errorf("安全边界：目标文件路径为目录而非普通文件 %q", targetPath)
	}
	return nil
}

// ResolveTargetPath resolves and validates the target file path for a manifest entry
// when only configHome is provided. For ".claude.json" legacy target_path entries with
// no explicit userHome supplied, the parent directory of configHome is accepted as the
// sibling user-home location.
func ResolveTargetPath(home, backupKey string, rec FileBackupRecord) (string, error) {
	return ResolveScopedTargetPath(home, "", backupKey, rec)
}

// ResolveScopedTargetPath resolves and containment-checks the target file path for backupKey:
//   - New v2 manifests use rec.TargetScope ("config_home" or "user_home"); "user_home" is
//     permitted strictly for ".claude.json".
//   - Legacy v0.1.2-v0.1.4 manifests with non-empty rec.TargetPath must be absolute, have
//     base name matching backupKey, have canonical parent matching configHome (or userHome
//     for ".claude.json", tolerating CLAUDE_CONFIG_DIR toggles, drive-letter case, 8.3 short
//     names, parent junctions, and already-deleted target files), and pass VerifySafeTargetFile.
func ResolveScopedTargetPath(configHome, userHome, backupKey string, rec FileBackupRecord) (string, error) {
	if err := ValidateBackupKey(backupKey); err != nil {
		return "", err
	}
	cleanConfigHome := strings.TrimSpace(configHome)
	if cleanConfigHome == "" {
		return "", fmt.Errorf("无法解析 %s 的目标路径：配置目录为空", backupKey)
	}
	if !filepath.IsAbs(cleanConfigHome) {
		return "", fmt.Errorf("配置目录必须为绝对路径：%q", configHome)
	}
	cleanConfigHome = filepath.Clean(cleanConfigHome)

	cleanUserHome := strings.TrimSpace(userHome)
	if cleanUserHome != "" {
		if !filepath.IsAbs(cleanUserHome) {
			return "", fmt.Errorf("用户主目录必须为绝对路径：%q", userHome)
		}
		cleanUserHome = filepath.Clean(cleanUserHome)
	}

	if tp := strings.TrimSpace(rec.TargetPath); tp != "" {
		if !filepath.IsAbs(tp) || hasParentTraversalSegment(tp) {
			return "", fmt.Errorf("备份清单中 %s 的 target_path 必须为安全绝对路径：%q", backupKey, tp)
		}
		cleanTP := filepath.Clean(tp)
		if !sameBaseName(filepath.Base(cleanTP), backupKey) {
			return "", fmt.Errorf("备份清单中 %s 的 target_path 文件名不匹配：%q", backupKey, tp)
		}

		tpParent := filepath.Dir(cleanTP)
		allowed := fsutil.SamePath(tpParent, cleanConfigHome)
		if !allowed && sameBaseName(backupKey, claudeSiblingStateKey) {
			if cleanUserHome != "" {
				allowed = fsutil.SamePath(tpParent, cleanUserHome)
			} else {
				inferredParent := filepath.Dir(cleanConfigHome)
				if inferredParent != cleanConfigHome {
					allowed = fsutil.SamePath(tpParent, inferredParent)
				}
			}
		}
		if !allowed {
			return "", fmt.Errorf("安全边界：备份清单中 %s 的 target_path 超出受管配置目录范围：%q", backupKey, tp)
		}
		if err := VerifySafeTargetFile(cleanTP); err != nil {
			return "", err
		}
		return cleanTP, nil
	}

	var resolved string
	switch rec.TargetScope {
	case "", ScopeConfigHome:
		resolved = filepath.Join(cleanConfigHome, backupKey)
	case ScopeUserHome:
		if !sameBaseName(backupKey, claudeSiblingStateKey) {
			return "", fmt.Errorf("安全边界：仅 %s 允许使用 %s 作用域（当前为 %s）", claudeSiblingStateKey, ScopeUserHome, backupKey)
		}
		targetHome := cleanUserHome
		if targetHome == "" {
			inferredParent := filepath.Dir(cleanConfigHome)
			if inferredParent == cleanConfigHome {
				return "", fmt.Errorf("无法解析 %s 的用户主目录作用域路径", backupKey)
			}
			targetHome = inferredParent
		}
		resolved = filepath.Join(targetHome, backupKey)
	default:
		return "", fmt.Errorf("备份清单中 %s 的 target_scope 不受支持：%q", backupKey, rec.TargetScope)
	}

	if err := VerifySafeTargetFile(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func sameBaseName(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func hasParentTraversalSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// ReadManifest reads and parses manifest.json from backupDir (compatible with schema v1 and v2).
func ReadManifest(backupDir string) (*BackupManifest, error) {
	data, err := os.ReadFile(filepath.Join(backupDir, ManifestFile))
	if err != nil {
		return nil, err
	}
	if err := CheckUTF16BOM(data, ManifestFile); err != nil {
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

// WriteManifest validates and atomically writes manifest.json into backupDir with owner-private
// access controls (0600 + non-fatal Windows NTFS Protected DACL).
func WriteManifest(backupDir string, m *BackupManifest) error {
	_, err := WriteManifestWithReport(backupDir, m)
	return err
}

// WriteManifestWithReport validates and atomically writes manifest.json with owner-private
// access controls, returning any non-fatal ACL degradation warning.
func WriteManifestWithReport(backupDir string, m *BackupManifest) (string, error) {
	if m == nil {
		return "", errors.New("备份清单不能为空")
	}
	if m.SchemaVersion == 0 {
		m.SchemaVersion = ManifestSchemaV2
	}
	if m.Files == nil {
		m.Files = map[string]FileBackupRecord{}
	}
	for k := range m.Files {
		if err := ValidateBackupKey(k); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return "", fmt.Errorf("创建备份目录失败：%w", err)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", fmt.Errorf("生成备份清单失败：%w", err)
	}
	data = append(data, '\n')
	_, warn, err := WritePrivateFile(filepath.Join(backupDir, ManifestFile), data, 0o600)
	if err != nil {
		return "", err
	}
	return warn, nil
}

// HasPreCrashBackupDir reports whether backupDir already holds at least one backed-up file
// on disk while manifest.json is absent (indicating an interrupted prior transaction, RT-NEW-8).
func HasPreCrashBackupDir(backupDir string) bool {
	if strings.TrimSpace(backupDir) == "" {
		return false
	}
	if _, err := os.Lstat(filepath.Join(backupDir, ManifestFile)); err == nil {
		return false
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !sameBaseName(e.Name(), ManifestFile) {
			return true
		}
	}
	return false
}

// EnsureFileBackup saves the first-touch original snapshot of name inside backupDir.
// Repeated calls for a file already recorded in existing, already present on disk inside
// backupDir, or during crash recovery of an interrupted multi-file transaction (where absent
// backup files denote files that did NOT pre-exist before the crashed run, RT-NEW-8)
// are strict no-ops so the user's true pre-onboarding state is never clobbered.
func EnsureFileBackup(backupDir string, existing *BackupManifest, name string, original []byte, existed, private bool) (string, error) {
	if err := ValidateBackupKey(name); err != nil {
		return "", err
	}
	if existing != nil {
		if _, alreadyBackedUp := existing.Files[name]; alreadyBackedUp {
			return "", nil
		}
	}
	target := filepath.Join(backupDir, name)
	if _, statErr := os.Lstat(target); statErr == nil {
		// Crash-recovery guard (RT-NEW-8 / UCI-3): never overwrite an existing backup file on disk.
		return "", nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("检查备份文件 %s 失败：%w", name, statErr)
	}

	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return "", fmt.Errorf("创建备份目录失败：%w", err)
	}
	if existed {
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
	if err := VerifySafeTargetFile(path); err != nil {
		return nil, false, err
	}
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

// CheckUTF16BOM detects UTF-16LE (FF FE) or UTF-16BE (FE FF) byte-order marks
// (commonly produced by Windows PowerShell 5.1 Out-File / >) and returns a clear
// Chinese UserError with actionable UTF-8 conversion guidance.
func CheckUTF16BOM(raw []byte, displayName string) error {
	var encName string
	switch {
	case bytes.HasPrefix(raw, utf16LEBOM):
		encName = "UTF-16LE"
	case bytes.HasPrefix(raw, utf16BEBOM):
		encName = "UTF-16BE"
	default:
		return nil
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = "配置文件"
	}
	return &ui.UserError{
		Title: fmt.Sprintf("检测到 %s 为 %s 编码，无法安全解析", displayName, encName),
		Cause: fmt.Sprintf("文件 %s 带有 %s 字节序标记（常见于 Windows PowerShell 5.1 默认 > / Out-File 重定向），而配置文件必须使用 UTF-8 编码。", displayName, encName),
		Fix: []string{
			fmt.Sprintf("请用记事本或 VS Code 打开 %s，将其另存为 UTF-8（无 BOM 或 UTF-8）编码后重试。", displayName),
		},
	}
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
	return fsutil.AtomicWriteFile(path, data, perm)
}

// WritePrivateFile atomically writes sensitive data with 0600 and non-fatal Windows NTFS protected DACL.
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

// ValidateTOML verifies that data (after checking UTF-16 BOM and stripping UTF-8 BOM) is syntactically valid TOML.
func ValidateTOML(data []byte) error {
	if err := CheckUTF16BOM(data, "TOML"); err != nil {
		return err
	}
	var doc map[string]any
	if err := toml.Unmarshal(StripUTF8BOM(data), &doc); err != nil {
		return fmt.Errorf("TOML 语法校验失败：%w", err)
	}
	return nil
}
