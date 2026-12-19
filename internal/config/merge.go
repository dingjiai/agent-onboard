package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
	toml "github.com/pelletier/go-toml/v2"
)

// writeAtomicFn defaults to fsutil.AtomicWriteFile and allows unit tests to inject write faults.
var writeAtomicFn = fsutil.AtomicWriteFile

// StagedWrite describes one file to atomically write or delete.
type StagedWrite struct {
	TargetPath  string
	OrigData    []byte
	OrigExisted bool
	NewData     []byte
	SkipWrite   bool
	Delete      bool
}

// CommitFiles atomically writes or deletes the staged config files, rolling back any
// earlier writes in this call if a later step fails.
func CommitFiles(files []StagedWrite) (*WriteResult, error) {
	type appliedWrite struct {
		path        string
		origData    []byte
		origExisted bool
	}
	var (
		applied      []appliedWrite
		writtenPaths []string
	)
	rollbackApplied := func() error {
		var errs []error
		for i := len(applied) - 1; i >= 0; i-- {
			item := applied[i]
			if item.origExisted {
				if rbErr := writeAtomicFn(item.path, item.origData, 0o600); rbErr != nil {
					errs = append(errs, fmt.Errorf(i18n.T("回滚恢复 %s 失败：%w", "failed to roll back %s: %w"), item.path, rbErr))
				}
			} else {
				if rbErr := fsutil.RemoveFilePreservingSymlink(item.path); rbErr != nil {
					errs = append(errs, fmt.Errorf(i18n.T("回滚删除 %s 失败：%w", "failed to remove %s during rollback: %w"), item.path, rbErr))
				}
			}
		}
		return errors.Join(errs...)
	}

	for _, f := range files {
		if f.SkipWrite {
			continue
		}
		if f.Delete {
			if f.OrigExisted {
				if err := fsutil.RemoveFilePreservingSymlink(f.TargetPath); err != nil {
					baseErr := fmt.Errorf(i18n.T("移除配置文件 %s 失败：%w", "failed to remove config file %s: %w"), f.TargetPath, err)
					if rbErr := rollbackApplied(); rbErr != nil {
						return nil, errors.Join(baseErr, rbErr)
					}
					return nil, baseErr
				}
				applied = append(applied, appliedWrite{
					path:        f.TargetPath,
					origData:    f.OrigData,
					origExisted: true,
				})
				writtenPaths = append(writtenPaths, f.TargetPath)
			}
			continue
		}
		if err := writeAtomicFn(f.TargetPath, f.NewData, 0o600); err != nil {
			baseErr := fmt.Errorf(i18n.T("写入配置文件 %s 失败：%w", "failed to write config file %s: %w"), f.TargetPath, err)
			if rbErr := rollbackApplied(); rbErr != nil {
				return nil, errors.Join(baseErr, rbErr)
			}
			return nil, baseErr
		}
		applied = append(applied, appliedWrite{
			path:        f.TargetPath,
			origData:    f.OrigData,
			origExisted: f.OrigExisted,
		})
		writtenPaths = append(writtenPaths, f.TargetPath)
	}

	return &WriteResult{WrittenPaths: writtenPaths}, nil
}

var (
	utf8BOM    = []byte{0xEF, 0xBB, 0xBF}
	utf16LEBOM = []byte{0xFF, 0xFE}
	utf16BEBOM = []byte{0xFE, 0xFF}
)

// CheckUTF16BOM rejects UTF-16LE/BE encoded config files with an actionable Chinese error.
func CheckUTF16BOM(data []byte, displayName string) error {
	if len(data) >= 2 && (bytes.HasPrefix(data, utf16LEBOM) || bytes.HasPrefix(data, utf16BEBOM)) {
		return &ui.UserError{
			Title: i18n.Tf("%s 使用了不受支持的 UTF-16 编码", "%s uses unsupported UTF-16 encoding", displayName),
			Cause: i18n.Tf("检测到 %s 包含 UTF-16 BOM 头（常见于旧版 Windows 记事本或 PowerShell 重定向）。", "Detected a UTF-16 BOM in %s (commonly created by legacy Windows Notepad or PowerShell redirection).", displayName),
			Fix:   []string{i18n.Tf("请用记事本或 VS Code 打开 %s，另存为 UTF-8 编码后重试。", "Open %s in Notepad or VS Code, save it as UTF-8, and try again.", displayName)},
		}
	}
	return nil
}

// StripUTF8BOM removes an optional leading UTF-8 BOM.
func StripUTF8BOM(data []byte) []byte {
	return bytes.TrimPrefix(data, utf8BOM)
}

// ReadOptional reads path if it exists. Missing files return (nil, false, nil);
// directories or non-regular files fail closed.
func ReadOptional(path string) ([]byte, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf(i18n.T("目标路径 %s 不是普通文件", "target path %s is not a regular file"), path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func nextCorruptBackupPath(targetPath string, now time.Time) string {
	base := strings.TrimSpace(targetPath) + ".corrupt"
	if _, err := os.Lstat(base); errors.Is(err, os.ErrNotExist) {
		return base
	}
	ts := base + "." + now.Format("20060102-150405")
	if _, err := os.Lstat(ts); errors.Is(err, os.ErrNotExist) {
		return ts
	}
	for i := 1; i <= 999; i++ {
		cand := fmt.Sprintf("%s.%d", ts, i)
		if _, err := os.Lstat(cand); errors.Is(err, os.ErrNotExist) {
			return cand
		}
	}
	return fmt.Sprintf("%s.%d", ts, now.UnixNano())
}

// BackupCorruptFile saves raw bytes of an unparseable config file to <targetPath>.corrupt
// (or <targetPath>.corrupt.<YYYYMMDD-HHMMSS> if an earlier backup already exists, mode 0600)
// so Write can rebuild a valid replacement without losing any previous broken file.
func BackupCorruptFile(targetPath string, raw []byte, displayName string) (string, error) {
	corruptPath := nextCorruptBackupPath(targetPath, time.Now())
	if err := writeAtomicFn(corruptPath, raw, 0o600); err != nil {
		return "", fmt.Errorf(i18n.T("备份损坏的 %s 失败：%w", "failed to back up malformed %s: %w"), displayName, err)
	}
	return i18n.Tf(
		"检测到现有 %s 格式损坏，已将原文件备份至 %s 并自动重建合法配置。",
		"Existing %s was malformed; backed up the original file to %s and rebuilt a valid config.",
		displayName, corruptPath,
	), nil
}

// ParseJSONObject checks for UTF-16 BOM, strips UTF-8 BOM, and parses raw as a single JSON object.
func ParseJSONObject(raw []byte, displayName string) (map[string]any, error) {
	if err := CheckUTF16BOM(raw, displayName); err != nil {
		return nil, err
	}
	cleaned := bytes.TrimSpace(StripUTF8BOM(raw))
	if len(cleaned) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(cleaned))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, &ui.UserError{
			Title: i18n.Tf("现有 %s 格式损坏，无法安全合并", "Existing %s is malformed and cannot be safely merged", displayName),
			Cause: i18n.Tf("解析 %s 失败：%v", "Failed to parse %s: %v", displayName, err),
			Fix:   []string{i18n.Tf("请检查或备份后移走现有的 %s 文件，再重试。", "Inspect or back up and move the existing %s file, then try again.", displayName)},
			Err:   err,
		}
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, &ui.UserError{
			Title: i18n.Tf("现有 %s 包含多余内容，无法安全合并", "Existing %s contains trailing content and cannot be safely merged", displayName),
			Cause: i18n.Tf("文件 %s 包含多个 JSON 片段或尾部非法字符。", "File %s contains multiple JSON documents or invalid trailing characters.", displayName),
			Fix:   []string{i18n.Tf("请检查并修复 %s 为合法的单个 JSON 对象后重试。", "Fix %s so it contains a single valid JSON object, then try again.", displayName)},
		}
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		return nil, &ui.UserError{
			Title: i18n.Tf("现有 %s 顶层结构不是 JSON 对象，无法安全合并", "Top-level value in %s is not a JSON object; cannot merge safely", displayName),
			Cause: i18n.Tf("期望 %s 的顶层为 JSON 对象（{...}）。", "Expected %s to contain a top-level JSON object ({...}).", displayName),
			Fix:   []string{i18n.Tf("请检查或备份后移走现有的 %s 文件，再重试。", "Inspect or back up and move the existing %s file, then try again.", displayName)},
		}
	}
	return obj, nil
}

// MarshalJSONObject deterministically encodes obj as pretty-printed JSON ending with '\n'.
func MarshalJSONObject(obj map[string]any) ([]byte, error) {
	if obj == nil {
		obj = map[string]any{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(obj); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ParseTOMLDoc parses raw TOML into a map[string]any using stable pelletier/go-toml/v2.
func ParseTOMLDoc(raw []byte, displayName string) (map[string]any, error) {
	if err := CheckUTF16BOM(raw, displayName); err != nil {
		return nil, err
	}
	cleaned := bytes.TrimSpace(StripUTF8BOM(raw))
	if len(cleaned) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := toml.Unmarshal(cleaned, &doc); err != nil {
		return nil, &ui.UserError{
			Title: i18n.Tf("现有 %s 格式损坏，无法安全合并", "Existing %s is malformed and cannot be safely merged", displayName),
			Cause: i18n.Tf("解析 %s 失败：%v", "Failed to parse %s: %v", displayName, err),
			Fix:   []string{i18n.Tf("请检查或备份后移走现有的 %s 文件，再重试。", "Inspect or back up and move the existing %s file, then try again.", displayName)},
			Err:   err,
		}
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

// MarshalTOMLDoc serializes doc to UTF-8 TOML bytes using stable pelletier/go-toml/v2.
func MarshalTOMLDoc(doc map[string]any) ([]byte, error) {
	if doc == nil {
		doc = map[string]any{}
	}
	out, err := toml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("生成 TOML 配置失败：%w", "failed to marshal TOML config: %w"), err)
	}
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	if err := ValidateTOML(out); err != nil {
		return nil, err
	}
	return out, nil
}

// ValidateTOML verifies that raw is valid UTF-8 TOML.
func ValidateTOML(raw []byte) error {
	if err := CheckUTF16BOM(raw, "TOML"); err != nil {
		return err
	}
	var doc map[string]any
	return toml.Unmarshal(StripUTF8BOM(raw), &doc)
}

// GetMapPath looks up a nested path inside a JSON/TOML map, failing closed if an intermediate
// value exists as a non-map scalar or array.
func GetMapPath(doc map[string]any, path []string) (any, bool, error) {
	if len(path) == 0 {
		return nil, false, errors.New(i18n.T("配置路径不能为空", "config path cannot be empty"))
	}
	cur := doc
	for i, seg := range path {
		if cur == nil {
			return nil, false, nil
		}
		val, exists := cur[seg]
		if !exists {
			return nil, false, nil
		}
		if i == len(path)-1 {
			return val, true, nil
		}
		next, ok := val.(map[string]any)
		if !ok || next == nil {
			return nil, false, &ui.UserError{
				Title: i18n.T("现有配置文件中存在类型冲突，无法安全合并", "Type conflict in existing config file; cannot merge safely"),
				Cause: i18n.Tf("配置项 %q 已存在但不是对象/表结构。", "Config key %q already exists but is not an object/table.", strings.Join(path[:i+1], ".")),
				Fix:   []string{i18n.T("请检查现有配置文件中的同名字段后重试。", "Check the conflicting key in your existing config file and try again.")},
			}
		}
		cur = next
	}
	return nil, false, nil
}

// SetMapPath sets a nested path inside doc, creating missing intermediate maps and failing
// closed if an intermediate segment is occupied by a non-map value.
func SetMapPath(doc map[string]any, path []string, value any) error {
	if doc == nil || len(path) == 0 {
		return errors.New(i18n.T("目标配置映射或路径为空", "target config map or path is empty"))
	}
	cur := doc
	for i, seg := range path {
		if i == len(path)-1 {
			cur[seg] = value
			return nil
		}
		existing, exists := cur[seg]
		if !exists || existing == nil {
			next := map[string]any{}
			cur[seg] = next
			cur = next
			continue
		}
		next, ok := existing.(map[string]any)
		if !ok {
			return &ui.UserError{
				Title: i18n.T("现有配置文件中存在类型冲突，无法安全合并", "Type conflict in existing config file; cannot merge safely"),
				Cause: i18n.Tf("配置项 %q 已存在但不是对象/表结构。", "Config key %q already exists but is not an object/table.", strings.Join(path[:i+1], ".")),
				Fix:   []string{i18n.T("请检查现有配置文件中的同名字段后重试。", "Check the conflicting key in your existing config file and try again.")},
			}
		}
		cur = next
	}
	return nil
}

// SetMapPathIfAbsent sets value at path only when path does not already exist in doc.
func SetMapPathIfAbsent(doc map[string]any, path []string, value any) (bool, error) {
	_, exists, err := GetMapPath(doc, path)
	if err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}
	if err := SetMapPath(doc, path, value); err != nil {
		return false, err
	}
	return true, nil
}

// DeleteMapPath removes path from doc if present and prunes empty parent maps created along path.
func DeleteMapPath(doc map[string]any, path []string) bool {
	if doc == nil || len(path) == 0 {
		return false
	}
	seg := path[0]
	val, exists := doc[seg]
	if !exists {
		return false
	}
	if len(path) == 1 {
		delete(doc, seg)
		return true
	}
	child, ok := val.(map[string]any)
	if !ok || child == nil {
		return false
	}
	removed := DeleteMapPath(child, path[1:])
	if removed && len(child) == 0 {
		delete(doc, seg)
	}
	return removed
}
