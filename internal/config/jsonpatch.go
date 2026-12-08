package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/ui"
)

// JSONPatchOp describes a single dotted-path JSON mutation.
type JSONPatchOp struct {
	Path       string
	DefaultKey string // Optional logical DefaultRule key when Policy == PolicySetIfAbsent
	Policy     string // PolicyOverwrite or PolicySetIfAbsent
	Value      any
}

func (op JSONPatchOp) defaultKey() string {
	if strings.TrimSpace(op.DefaultKey) != "" {
		return op.DefaultKey
	}
	return op.Path
}

// JSONPatchResult captures the merged JSON output and its managed-entry metadata.
type JSONPatchResult struct {
	Data            []byte
	ManagedEntries  []ManagedEntry
	AppliedPaths    []string
	AppliedDefaults []string
	SkippedPaths    []string
}

// JSONRestoreAction describes the planned action for one JSON file during two-phase restore.
type JSONRestoreAction string

const (
	JSONRestoreSnapshot JSONRestoreAction = "snapshot"
	JSONRestoreDelete   JSONRestoreAction = "delete"
	JSONRestoreSurgical JSONRestoreAction = "surgical"
	JSONRestoreNoop     JSONRestoreAction = "noop"
)

// JSONRestorePlan is the pre-checked Phase 1 plan for restoring a single JSON file.
type JSONRestorePlan struct {
	BackupKey        string
	TargetPath       string
	Private          bool
	Action           JSONRestoreAction
	Data             []byte
	PreservedMessage string
	SkippedEntries   []string
}

// ParseJSONObject checks for UTF-16 BOM, strips UTF-8 BOM, and parses raw as a single JSON object.
// Empty or whitespace-only input returns an empty map. Non-object or corrupt JSON fails closed.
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

// MarshalJSONObject deterministically encodes obj as pretty-printed JSON ending with '\n'
// without HTML-escaping '&', '<', or '>'.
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

func splitJSONPath(dotPath string) ([]string, error) {
	if strings.TrimSpace(dotPath) == "" || strings.TrimSpace(dotPath) != dotPath {
		return nil, fmt.Errorf("无效的 JSON 路径：%q", dotPath)
	}
	parts := strings.Split(dotPath, ".")
	for _, p := range parts {
		if p == "" {
			return nil, fmt.Errorf("JSON 路径包含空段：%q", dotPath)
		}
	}
	return parts, nil
}

// GetJSONPath reads a dotted path from obj.
// Returns (nil, false, nil) if the key or any ancestor does not exist.
// Returns an error if an intermediate segment exists and is not a JSON object.
func GetJSONPath(obj map[string]any, dotPath string) (any, bool, error) {
	parts, err := splitJSONPath(dotPath)
	if err != nil {
		return nil, false, err
	}
	cur := obj
	for i := 0; i < len(parts)-1; i++ {
		if cur == nil {
			return nil, false, nil
		}
		next, exists := cur[parts[i]]
		if !exists {
			return nil, false, nil
		}
		nextMap, ok := next.(map[string]any)
		if !ok || nextMap == nil {
			return nil, false, &ui.UserError{
				Title: fmt.Sprintf("配置节点 %s 类型冲突，已停止自动修改", strings.Join(parts[:i+1], ".")),
				Cause: fmt.Sprintf("现有配置中的 %s 不是 JSON 对象，无法安全读写 %s。", strings.Join(parts[:i+1], "."), dotPath),
				Fix:   []string{"请检查现有 JSON 配置文件结构后重试，或备份后移除异常节点。"},
			}
		}
		cur = nextMap
	}
	if cur == nil {
		return nil, false, nil
	}
	val, exists := cur[parts[len(parts)-1]]
	return val, exists, nil
}

// SetJSONPath writes val at dotPath inside obj, creating missing parent objects as needed.
// Fails closed if any existing ancestor is not a JSON object.
func SetJSONPath(obj map[string]any, dotPath string, val any) (preExisted bool, sectionCreated bool, err error) {
	pre, createdPrefixes, err := setJSONPathTrackingCreated(obj, dotPath, val)
	return pre, len(createdPrefixes) > 0, err
}

func setJSONPathTrackingCreated(obj map[string]any, dotPath string, val any) (preExisted bool, createdPrefixes []string, err error) {
	parts, err := splitJSONPath(dotPath)
	if err != nil {
		return false, nil, err
	}
	if obj == nil {
		return false, nil, errors.New("目标 JSON 对象不能为空")
	}
	// Pre-validate all existing ancestors before mutating obj.
	cur := obj
	for i := 0; i < len(parts)-1; i++ {
		next, exists := cur[parts[i]]
		if !exists {
			break
		}
		nextMap, ok := next.(map[string]any)
		if !ok || nextMap == nil {
			return false, nil, &ui.UserError{
				Title: fmt.Sprintf("配置节点 %s 类型冲突，已停止自动修改", strings.Join(parts[:i+1], ".")),
				Cause: fmt.Sprintf("现有配置中的 %s 不是 JSON 对象，无法安全写入 %s。", strings.Join(parts[:i+1], "."), dotPath),
				Fix:   []string{"请检查现有 JSON 配置文件结构后重试，或备份后移除异常节点。"},
			}
		}
		cur = nextMap
	}

	cur = obj
	for i := 0; i < len(parts)-1; i++ {
		next, exists := cur[parts[i]]
		if !exists {
			child := map[string]any{}
			cur[parts[i]] = child
			cur = child
			createdPrefixes = append(createdPrefixes, strings.Join(parts[:i+1], "."))
			continue
		}
		cur = next.(map[string]any)
	}
	leaf := parts[len(parts)-1]
	_, preExisted = cur[leaf]
	cur[leaf] = val
	return preExisted, createdPrefixes, nil
}

// DeleteJSONPath removes dotPath from obj. If pruneEmptyParents is true, empty parent
// objects along the deleted path are recursively pruned.
func DeleteJSONPath(obj map[string]any, dotPath string, pruneEmptyParents bool) (bool, error) {
	parts, err := splitJSONPath(dotPath)
	if err != nil {
		return false, err
	}
	if obj == nil {
		return false, nil
	}
	parents := make([]map[string]any, 0, len(parts))
	cur := obj
	for i := 0; i < len(parts)-1; i++ {
		next, exists := cur[parts[i]]
		if !exists {
			return false, nil
		}
		nextMap, ok := next.(map[string]any)
		if !ok || nextMap == nil {
			return false, &ui.UserError{
				Title: fmt.Sprintf("配置节点 %s 类型冲突，无法安全撤回", strings.Join(parts[:i+1], ".")),
				Cause: fmt.Sprintf("现有配置中的 %s 不是 JSON 对象，无法安全删除 %s。", strings.Join(parts[:i+1], "."), dotPath),
				Fix:   []string{"如需强制恢复原始备份，请附加 --force 参数重试。"},
			}
		}
		parents = append(parents, cur)
		cur = nextMap
	}
	leaf := parts[len(parts)-1]
	if _, exists := cur[leaf]; !exists {
		return false, nil
	}
	delete(cur, leaf)

	if pruneEmptyParents {
		pruneEmptyParentChain(parents, parts, cur)
	}
	return true, nil
}

func pruneEmptyParentChain(parents []map[string]any, parts []string, leafContainer map[string]any) {
	child := leafContainer
	for i := len(parents) - 1; i >= 0; i-- {
		if len(child) > 0 {
			break
		}
		delete(parents[i], parts[i])
		child = parents[i]
	}
}

// pruneEmptyAncestorsForPath walks dotPath's existing ancestor objects bottom-up and deletes any
// empty intermediate maps ({}) that did not pre-exist as objects in origBaseline (when provided).
func pruneEmptyAncestorsForPath(obj map[string]any, dotPath string, origBaseline map[string]any) {
	parts, err := splitJSONPath(dotPath)
	if err != nil || len(parts) <= 1 || obj == nil {
		return
	}
	parents := make([]map[string]any, 0, len(parts)-1)
	cur := obj
	depth := 0
	for i := 0; i < len(parts)-1; i++ {
		next, exists := cur[parts[i]]
		if !exists {
			break
		}
		nextMap, ok := next.(map[string]any)
		if !ok || nextMap == nil {
			return
		}
		parents = append(parents, cur)
		cur = nextMap
		depth = i + 1
	}
	if depth == 0 {
		return
	}

	child := cur
	for i := depth - 1; i >= 0; i-- {
		if len(child) > 0 {
			break
		}
		prefix := strings.Join(parts[:i+1], ".")
		if origBaseline != nil {
			if _, existedInOrig, err := GetJSONPath(origBaseline, prefix); err == nil && existedInOrig {
				break
			}
		}
		delete(parents[i], parts[i])
		child = parents[i]
	}
}

func ancestorPrefixesOf(dotPath string) []string {
	parts := strings.Split(dotPath, ".")
	if len(parts) <= 1 {
		return nil
	}
	prefixes := make([]string, 0, len(parts)-1)
	for i := 1; i < len(parts); i++ {
		prefixes = append(prefixes, strings.Join(parts[:i], "."))
	}
	return prefixes
}

func hasAnyCreatedAncestor(dotPath string, createdSections map[string]bool) bool {
	for _, p := range ancestorPrefixesOf(dotPath) {
		if createdSections[p] {
			return true
		}
	}
	return false
}

// ApplyJSONPatch applies ops to original JSON bytes, computes canonical managed-entry
// SHA-256 hashes (zero plaintext secrets), and preserves first-touch & created-section
// metadata across multi-run / multi-version upgrades (CFG-P1-1).
func ApplyJSONPatch(original []byte, displayName string, ops []JSONPatchOp, prevRecord *FileBackupRecord) (*JSONPatchResult, error) {
	obj, err := ParseJSONObject(original, displayName)
	if err != nil {
		return nil, err
	}

	// Pre-validate all op paths and existing ancestor types before mutating obj.
	for _, op := range ops {
		if op.Policy != PolicyOverwrite && op.Policy != PolicySetIfAbsent {
			return nil, fmt.Errorf("不支持的托管策略 %q（路径 %s）", op.Policy, op.Path)
		}
		if _, _, err := GetJSONPath(obj, op.Path); err != nil {
			return nil, err
		}
	}

	prevByPath := map[string]ManagedEntry{}
	// Seed createdSections from previous managed entries so new sibling keys added in
	// later runs/versions under a previously-created parent (e.g. "env") inherit SectionCreated=true!
	createdSections := map[string]bool{}
	if prevRecord != nil {
		for _, e := range prevRecord.ManagedEntries {
			prevByPath[e.Path] = e
			if e.SectionCreated {
				if !prevRecord.OriginalExisted {
					for _, anc := range ancestorPrefixesOf(e.Path) {
						createdSections[anc] = true
					}
				} else if p := parentPathOf(e.Path); p != "" {
					createdSections[p] = true
				}
			}
		}
	}

	res := &JSONPatchResult{}
	for _, op := range ops {
		curVal, exists, err := GetJSONPath(obj, op.Path)
		if err != nil {
			return nil, err
		}
		prevEntry, hadPrev := prevByPath[op.Path]

		switch op.Policy {
		case PolicySetIfAbsent:
			if exists {
				res.SkippedPaths = append(res.SkippedPaths, op.Path)
				if hadPrev && prevEntry.Policy == PolicySetIfAbsent {
					curHash, err := CanonicalJSONSHA256(op.Path, curVal)
					if err != nil {
						return nil, err
					}
					if curHash == prevEntry.WrittenSHA256 {
						res.ManagedEntries = append(res.ManagedEntries, prevEntry)
					}
				}
				continue
			}
			_, createdPrefs, err := setJSONPathTrackingCreated(obj, op.Path, op.Value)
			if err != nil {
				return nil, err
			}
			for _, cp := range createdPrefs {
				createdSections[cp] = true
			}
			writtenHash, err := CanonicalJSONSHA256(op.Path, op.Value)
			if err != nil {
				return nil, err
			}
			entry := ManagedEntry{
				Path:           op.Path,
				Policy:         PolicySetIfAbsent,
				PreExisted:     false,
				SectionCreated: len(createdPrefs) > 0 || hasAnyCreatedAncestor(op.Path, createdSections),
				WrittenSHA256:  writtenHash,
			}
			if hadPrev {
				entry.PreExisted = prevEntry.PreExisted
				entry.SectionCreated = prevEntry.SectionCreated || entry.SectionCreated
			}
			res.ManagedEntries = append(res.ManagedEntries, entry)
			res.AppliedPaths = append(res.AppliedPaths, op.Path)
			res.AppliedDefaults = append(res.AppliedDefaults, op.defaultKey())

		case PolicyOverwrite:
			preExisted, createdPrefs, err := setJSONPathTrackingCreated(obj, op.Path, op.Value)
			if err != nil {
				return nil, err
			}
			for _, cp := range createdPrefs {
				createdSections[cp] = true
			}
			writtenHash, err := CanonicalJSONSHA256(op.Path, op.Value)
			if err != nil {
				return nil, err
			}
			entry := ManagedEntry{
				Path:           op.Path,
				Policy:         PolicyOverwrite,
				PreExisted:     preExisted,
				SectionCreated: len(createdPrefs) > 0 || hasAnyCreatedAncestor(op.Path, createdSections),
				WrittenSHA256:  writtenHash,
			}
			if hadPrev {
				entry.PreExisted = prevEntry.PreExisted
				entry.SectionCreated = prevEntry.SectionCreated || hasAnyCreatedAncestor(op.Path, createdSections)
			}
			res.ManagedEntries = append(res.ManagedEntries, entry)
			res.AppliedPaths = append(res.AppliedPaths, op.Path)
		}
	}

	encoded, err := MarshalJSONObject(obj)
	if err != nil {
		return nil, fmt.Errorf("序列化 %s 失败：%w", displayName, err)
	}
	res.Data = encoded
	return res, nil
}

func parentPathOf(dotPath string) string {
	idx := strings.LastIndex(dotPath, ".")
	if idx <= 0 {
		return ""
	}
	return dotPath[:idx]
}

// PlanJSONRestore executes Phase 1 (read-only pre-check & surgical revert planning)
// for a single JSON file recorded in BackupManifest. No disk mutations are performed.
func PlanJSONRestore(backupDir, home, backupKey string, rec FileBackupRecord, schemaVersion int, force bool) (*JSONRestorePlan, error) {
	return PlanJSONRestoreWithScope(backupDir, home, "", backupKey, rec, schemaVersion, force)
}

// PlanJSONRestoreWithScope executes Phase 1 restore planning for a JSON file using explicit configHome and userHome scopes.
func PlanJSONRestoreWithScope(backupDir, configHome, userHome, backupKey string, rec FileBackupRecord, schemaVersion int, force bool) (*JSONRestorePlan, error) {
	targetPath, err := ResolveScopedTargetPath(configHome, userHome, backupKey, rec)
	if err != nil {
		return nil, err
	}

	plan := &JSONRestorePlan{
		BackupKey:  backupKey,
		TargetPath: targetPath,
		Private:    rec.Private,
	}

	readBackup := func() ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(backupDir, backupKey))
		if err != nil {
			return nil, fmt.Errorf("读取备份文件 %s 失败：%w", backupKey, err)
		}
		return b, nil
	}

	// Force mode: unconditionally revert to original snapshot or remove newly created file.
	if force {
		if rec.OriginalExisted {
			backupData, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.Action = JSONRestoreSnapshot
			plan.Data = backupData
		} else {
			plan.Action = JSONRestoreDelete
		}
		return plan, nil
	}

	current, exists, err := ReadOptional(targetPath)
	if err != nil {
		return nil, fmt.Errorf("检查 %s 失败：%w", backupKey, err)
	}
	if !exists {
		if rec.OriginalExisted {
			backupData, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.Action = JSONRestoreSnapshot
			plan.Data = backupData
		} else {
			plan.Action = JSONRestoreNoop
		}
		return plan, nil
	}

	// Fast path: whole file untouched since last managed write.
	if rec.ManagedSHA256 != "" && SHA256Hex(current) == rec.ManagedSHA256 {
		if rec.OriginalExisted {
			backupData, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.Action = JSONRestoreSnapshot
			plan.Data = backupData
		} else {
			plan.Action = JSONRestoreDelete
		}
		return plan, nil
	}

	// File changed since our last write.
	if len(rec.ManagedEntries) == 0 {
		if schemaVersion < ManifestSchemaV2 {
			return nil, legacyV1TamperError(backupKey)
		}
		plan.Action = JSONRestoreNoop
		return plan, nil
	}

	// Manifest v2 surgical rollback: parse current JSON and verify every managed entry.
	curObj, err := ParseJSONObject(current, backupKey)
	if err != nil {
		var ue *ui.UserError
		if errors.As(err, &ue) && strings.Contains(ue.Title, "UTF-16") {
			return nil, err
		}
		return nil, &ui.UserError{
			Title: fmt.Sprintf("检测到 %s 格式已损坏或被外部修改，已停止还原", backupKey),
			Cause: err.Error(),
			Fix: []string{
				"请先检查该文件内容是否需要保留。",
				"如确定要强制覆盖还原为备份快照，请附加 --force 参数重试。",
			},
			Err: err,
		}
	}

	var origObj map[string]any
	origLoaded := false
	ensureOrigObj := func() (map[string]any, error) {
		if origLoaded {
			return origObj, nil
		}
		backupData, err := readBackup()
		if err != nil {
			return nil, err
		}
		parsed, err := ParseJSONObject(backupData, backupKey+"（备份）")
		if err != nil {
			return nil, err
		}
		origObj = parsed
		origLoaded = true
		return origObj, nil
	}

	var postPruneCandidates []string

	for _, entry := range rec.ManagedEntries {
		curVal, found, err := GetJSONPath(curObj, entry.Path)
		if err != nil {
			return nil, &ui.UserError{
				Title: fmt.Sprintf("检测到 %s 中的受管节点结构被修改，已停止还原", backupKey),
				Cause: err.Error(),
				Fix: []string{
					"如需保留手动修改，无需继续操作。",
					"如确定要强制覆盖还原，请附加 --force 参数重试。",
				},
				Err: err,
			}
		}

		var curHash string
		if found {
			curHash, err = CanonicalJSONSHA256(entry.Path, curVal)
			if err != nil {
				return nil, err
			}
		}

		if entry.SectionCreated || !rec.OriginalExisted {
			postPruneCandidates = append(postPruneCandidates, entry.Path)
		}

		switch entry.Policy {
		case PolicyOverwrite:
			if !found || curHash != entry.WrittenSHA256 {
				return nil, &ui.UserError{
					Title: fmt.Sprintf("检测到 %s 已被手动修改，已停止还原", backupKey),
					Cause: fmt.Sprintf("受管配置项 %s 与 agent-onboard 写入时的校验值不一致，为避免覆盖你的手工改动已中止操作。", entry.Path),
					Fix: []string{
						"如需保留手动修改，无需继续操作。",
						"如确定要强制覆盖还原，请附加 --force 参数重试。",
					},
				}
			}
			if entry.PreExisted {
				orig, err := ensureOrigObj()
				if err != nil {
					return nil, err
				}
				origVal, origFound, err := GetJSONPath(orig, entry.Path)
				if err != nil {
					return nil, err
				}
				if origFound {
					if _, _, err := SetJSONPath(curObj, entry.Path, origVal); err != nil {
						return nil, err
					}
				} else {
					if _, err := DeleteJSONPath(curObj, entry.Path, entry.SectionCreated); err != nil {
						return nil, err
					}
				}
			} else {
				if _, err := DeleteJSONPath(curObj, entry.Path, entry.SectionCreated); err != nil {
					return nil, err
				}
			}

		case PolicySetIfAbsent:
			if !found {
				continue
			}
			if curHash != entry.WrittenSHA256 {
				plan.SkippedEntries = append(plan.SkippedEntries, entry.Path)
				continue
			}
			if entry.PreExisted {
				orig, err := ensureOrigObj()
				if err != nil {
					return nil, err
				}
				origVal, origFound, err := GetJSONPath(orig, entry.Path)
				if err != nil {
					return nil, err
				}
				if origFound {
					if _, _, err := SetJSONPath(curObj, entry.Path, origVal); err != nil {
						return nil, err
					}
				} else {
					if _, err := DeleteJSONPath(curObj, entry.Path, entry.SectionCreated); err != nil {
						return nil, err
					}
				}
			} else {
				if _, err := DeleteJSONPath(curObj, entry.Path, entry.SectionCreated); err != nil {
					return nil, err
				}
			}

		default:
			return nil, fmt.Errorf("未知的托管策略 %q（文件 %s，路径 %s）", entry.Policy, backupKey, entry.Path)
		}
	}

	// Post-loop empty-parent pruning pass (CFG-P1-1): clean up any empty parent objects
	// (such as {"env":{}}) created by agent-onboard across multi-run / multi-version writes,
	// even if a later-added sibling key had SectionCreated=false in an older v0.1.4 manifest.
	if len(postPruneCandidates) > 0 {
		var baseline map[string]any
		if rec.OriginalExisted {
			if orig, err := ensureOrigObj(); err == nil {
				baseline = orig
			}
		}
		for _, p := range postPruneCandidates {
			pruneEmptyAncestorsForPath(curObj, p, baseline)
		}
	}

	if !rec.OriginalExisted && len(curObj) == 0 {
		plan.Action = JSONRestoreDelete
		return plan, nil
	}

	encoded, err := MarshalJSONObject(curObj)
	if err != nil {
		return nil, fmt.Errorf("序列化撤回后的 %s 失败：%w", backupKey, err)
	}
	plan.Action = JSONRestoreSurgical
	plan.Data = encoded
	plan.PreservedMessage = fmt.Sprintf("已精准撤回 %s 中的受管配置，并保留你或客户端新增的其他配置项。", backupKey)
	return plan, nil
}

// ExecuteJSONRestorePlan executes Phase 2 for a single pre-checked JSONRestorePlan.
func ExecuteJSONRestorePlan(plan *JSONRestorePlan) error {
	if plan == nil || plan.Action == JSONRestoreNoop {
		return nil
	}
	switch plan.Action {
	case JSONRestoreDelete:
		if err := os.Remove(plan.TargetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("清理新建文件 %s 失败：%w", plan.BackupKey, err)
		}
		return nil
	case JSONRestoreSnapshot, JSONRestoreSurgical:
		if err := os.MkdirAll(filepath.Dir(plan.TargetPath), 0o700); err != nil {
			return fmt.Errorf("创建目标目录失败：%w", err)
		}
		if plan.Private {
			if _, _, err := WritePrivateFile(plan.TargetPath, plan.Data, 0o600); err != nil {
				return fmt.Errorf("还原 %s 失败：%w", plan.BackupKey, err)
			}
			return nil
		}
		if err := WriteFileAtomic(plan.TargetPath, plan.Data, 0o600); err != nil {
			return fmt.Errorf("还原 %s 失败：%w", plan.BackupKey, err)
		}
		return nil
	default:
		return fmt.Errorf("不支持的恢复动作：%q", plan.Action)
	}
}
