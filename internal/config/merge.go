package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/ui"
	toml "github.com/pelletier/go-toml/v2"
)

var (
	utf8BOM    = []byte{0xEF, 0xBB, 0xBF}
	utf16LEBOM = []byte{0xFF, 0xFE}
	utf16BEBOM = []byte{0xFE, 0xFF}
)

// CheckUTF16BOM rejects UTF-16LE/BE encoded config files with an actionable Chinese error.
func CheckUTF16BOM(data []byte, displayName string) error {
	if len(data) >= 2 && (bytes.HasPrefix(data, utf16LEBOM) || bytes.HasPrefix(data, utf16BEBOM)) {
		return &ui.UserError{
			Title: fmt.Sprintf("%s 使用了不受支持的 UTF-16 编码", displayName),
			Cause: fmt.Sprintf("检测到 %s 包含 UTF-16 BOM 头（常见于旧版 Windows 记事本或 PowerShell 重定向）。", displayName),
			Fix:   []string{fmt.Sprintf("请用记事本或 VS Code 打开 %s，另存为 UTF-8 编码后重试。", displayName)},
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
		return nil, false, fmt.Errorf("目标路径 %s 不是普通文件", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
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
			Title: fmt.Sprintf("现有 %s 格式损坏，无法安全合并", displayName),
			Cause: fmt.Sprintf("解析 %s 失败：%v", displayName, err),
			Fix:   []string{fmt.Sprintf("请检查或备份后移走现有的 %s 文件，再重试。", displayName)},
			Err:   err,
		}
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, &ui.UserError{
			Title: fmt.Sprintf("现有 %s 包含多余内容，无法安全合并", displayName),
			Cause: fmt.Sprintf("文件 %s 包含多个 JSON 片段或尾部非法字符。", displayName),
			Fix:   []string{fmt.Sprintf("请检查并修复 %s 为合法的单个 JSON 对象后重试。", displayName)},
		}
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		return nil, &ui.UserError{
			Title: fmt.Sprintf("现有 %s 顶层结构不是 JSON 对象，无法安全合并", displayName),
			Cause: fmt.Sprintf("期望 %s 的顶层为 JSON 对象（{...}）。", displayName),
			Fix:   []string{fmt.Sprintf("请检查或备份后移走现有的 %s 文件，再重试。", displayName)},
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
			Title: fmt.Sprintf("现有 %s 格式损坏，无法安全合并", displayName),
			Cause: fmt.Sprintf("解析 %s 失败：%v", displayName, err),
			Fix:   []string{fmt.Sprintf("请检查或备份后移走现有的 %s 文件，再重试。", displayName)},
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
		return nil, fmt.Errorf("生成 TOML 配置失败：%w", err)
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
		return nil, false, errors.New("配置路径不能为空")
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
				Title: "现有配置文件中存在类型冲突，无法安全合并",
				Cause: fmt.Sprintf("配置项 %q 已存在但不是对象/表结构。", strings.Join(path[:i+1], ".")),
				Fix:   []string{"请检查现有配置文件中的同名字段后重试。"},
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
		return errors.New("目标配置映射或路径为空")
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
				Title: "现有配置文件中存在类型冲突，无法安全合并",
				Cause: fmt.Sprintf("配置项 %q 已存在但不是对象/表结构。", strings.Join(path[:i+1], ".")),
				Fix:   []string{"请检查现有配置文件中的同名字段后重试。"},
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

// ApplyDefaultRulesToMap evaluates active DefaultRules for (fileKey, targetOS) on doc
// using Set-if-Absent semantics and returns applied rule keys and dotted paths.
func ApplyDefaultRulesToMap(
	doc map[string]any,
	rules []DefaultRule,
	fileKey, targetOS string,
) (appliedKeys []string, createdDotPaths []string, err error) {
	for _, rule := range ActiveDefaultRules(rules, fileKey, targetOS) {
		path := rule.Path
		if len(path) == 0 {
			path = strings.Split(rule.DotPath(), ".")
		}
		applied, setErr := SetMapPathIfAbsent(doc, path, rule.Value)
		if setErr != nil {
			return nil, nil, setErr
		}
		if applied {
			appliedKeys = append(appliedKeys, rule.Key)
			createdDotPaths = append(createdDotPaths, rule.DotPath())
		}
	}
	return appliedKeys, createdDotPaths, nil
}
