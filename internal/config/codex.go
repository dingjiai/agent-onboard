package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	toml "github.com/pelletier/go-toml/v2"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// writePrivateFileWithReport is a package seam defaulting to state.AtomicWritePrivateFileWithReport.
var writePrivateFileWithReport = state.AtomicWritePrivateFileWithReport

const (
	CodexProviderID               = "custom"
	CodexWindowsSandboxDefaultKey = "windows.sandbox"
	codexWindowsSandboxDefaultVal = "unelevated"

	backupDirName = BackupDirName
	manifestFile  = ManifestFile
)

// Compile-time interface assertions.
var (
	_ Writer            = (*CodexWriter)(nil)
	_ DefaultsPreviewer = (*CodexWriter)(nil)
	_ BackupLocator     = (*CodexWriter)(nil)
	_ RestorePlanner    = (*CodexWriter)(nil)
)

// CodexWriter manages ~/.codex/config.toml and ~/.codex/auth.json.
type CodexWriter struct {
	Home string
}

// CodexHome resolves the Codex config directory, honoring CODEX_HOME.
func CodexHome() (string, error) {
	if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
		return filepath.Clean(v), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法确定用户主目录：%w", err)
	}
	return filepath.Join(home, ".codex"), nil
}

// NewCodexWriter constructs a CodexWriter targeting home.
func NewCodexWriter(home string) *CodexWriter {
	return &CodexWriter{Home: home}
}

func (w *CodexWriter) ClientID() string { return "codex" }

func (w *CodexWriter) BackupDir() string {
	return filepath.Join(w.Home, BackupDirName)
}

func (w *CodexWriter) TargetPaths() []string {
	return []string{
		filepath.Join(w.Home, "config.toml"),
		filepath.Join(w.Home, "auth.json"),
	}
}

// PreviewDefaults reports the safe out-of-box defaults that CodexWriter.Write will
// apply (or keep untouched if already set) for targetOS.
func (w *CodexWriter) PreviewDefaults(targetOS string) ([]DefaultPreview, error) {
	if !isWindowsTargetOS(targetOS) {
		return nil, nil
	}

	alreadySet := false
	if strings.TrimSpace(w.Home) != "" {
		raw, exists, err := ReadOptional(filepath.Join(w.Home, "config.toml"))
		if err != nil {
			return nil, fmt.Errorf("读取 config.toml 失败：%w", err)
		}
		if exists {
			doc, err := parseCodexTOMLDoc(raw, "config.toml")
			if err != nil {
				return nil, err
			}
			_, hasSandbox, err := getTOMLPath(doc, CodexWindowsSandboxDefaultKey)
			if err != nil {
				return nil, err
			}
			alreadySet = hasSandbox
		}
	}

	label := "Windows 免管理员沙箱（unelevated，避免首次打开弹出英文选择界面；卸载时自动撤回）"
	if alreadySet {
		label = "检测到你已配置过 Windows 沙箱模式，将保持原样不修改"
	}
	return []DefaultPreview{
		{
			Key:        CodexWindowsSandboxDefaultKey,
			Label:      label,
			AlreadySet: alreadySet,
			Tier:       2,
		},
	}, nil
}

// Write backs up existing files on first touch, merges only the connection
// elements (plus Tier 2 Set-if-Absent Windows sandbox default when TargetOS == "windows")
// into config.toml and auth.json, and atomically writes the results with manifest v2
// field-level SHA-256 tamper records (zero plaintext credentials).
func (w *CodexWriter) Write(opts WriteOptions) (*WriteResult, error) {
	if w.Home == "" {
		return nil, errors.New("Codex 配置目录未指定")
	}
	if strings.TrimSpace(opts.BaseURL) == "" || strings.TrimSpace(opts.APIKey) == "" || strings.TrimSpace(opts.Model) == "" {
		return nil, errors.New("BaseURL、APIKey 和 Model 均不能为空")
	}

	if err := os.MkdirAll(w.Home, 0o700); err != nil {
		return nil, fmt.Errorf("创建 Codex 配置目录失败：%w", err)
	}

	configPath := filepath.Join(w.Home, "config.toml")
	origConfig, configExisted, err := ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf("读取 config.toml 失败：%w", err)
	}

	authPath := filepath.Join(w.Home, "auth.json")
	origAuth, authExisted, err := ReadOptional(authPath)
	if err != nil {
		return nil, fmt.Errorf("读取 auth.json 失败：%w", err)
	}

	backupDir := w.BackupDir()
	existingManifest, err := ReadManifest(backupDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, &ui.UserError{
				Title: "检测到备份清单损坏或无法读取，已停止写入",
				Cause: fmt.Sprintf("读取 %s 失败：%v（为防止覆盖首次备份快照已中止本次写入）。", filepath.Join(backupDir, ManifestFile), err),
				Fix: []string{
					"请先检查并妥善留存备份目录中的原始配置文件。",
					"确认原始备份无误后，再移走损坏的 manifest.json 重试。",
				},
				Err: err,
			}
		}
		existingManifest = nil
	}

	prevConfigRec, err := resolvePrevConfigRecord(backupDir, existingManifest)
	if err != nil {
		return nil, err
	}
	prevAuthRec, err := resolvePrevAuthRecord(backupDir, existingManifest)
	if err != nil {
		return nil, err
	}

	tomlRes, err := mergeCodexTOML(origConfig, opts, prevConfigRec)
	if err != nil {
		return nil, err
	}

	authRes, err := ApplyJSONPatch(
		origAuth,
		"auth.json",
		[]JSONPatchOp{
			{
				Path:   "OPENAI_API_KEY",
				Policy: PolicyOverwrite,
				Value:  opts.APIKey,
			},
		},
		prevAuthRec,
	)
	if err != nil {
		return nil, err
	}

	_, backupStatErr := os.Stat(backupDir)
	cleanupBackupDir := existingManifest == nil && errors.Is(backupStatErr, os.ErrNotExist)
	defer func() {
		if cleanupBackupDir {
			_ = state.RemoveAllWithRetry(backupDir)
		}
	}()

	var warnings []string
	if warn, err := EnsureFileBackup(backupDir, existingManifest, "config.toml", origConfig, configExisted, false); err != nil {
		return nil, err
	} else {
		warnings = AppendUniqueWarning(warnings, warn)
	}
	if warn, err := EnsureFileBackup(backupDir, existingManifest, "auth.json", origAuth, authExisted, true); err != nil {
		return nil, err
	} else {
		warnings = AppendUniqueWarning(warnings, warn)
	}

	if err := WriteFileAtomic(configPath, []byte(tomlRes.Content), 0o600); err != nil {
		return nil, fmt.Errorf("写入 config.toml 失败：%w", err)
	}
	if _, warn, err := WritePrivateFile(authPath, authRes.Data, 0o600); err != nil {
		RollbackFile(configPath, origConfig, configExisted, false)
		return nil, fmt.Errorf("写入 auth.json 失败：%w", err)
	} else {
		warnings = AppendUniqueWarning(warnings, warn)
	}

	m := BackupManifest{
		SchemaVersion: ManifestSchemaV2,
		Files:         map[string]FileBackupRecord{},
	}
	if existingManifest != nil {
		for k, v := range existingManifest.Files {
			m.Files[k] = v
		}
	}

	origCfgFlag := configExisted
	if existingManifest != nil {
		if prev, ok := existingManifest.Files["config.toml"]; ok {
			origCfgFlag = prev.OriginalExisted
		}
	}
	m.Files["config.toml"] = FileBackupRecord{
		OriginalExisted: origCfgFlag,
		ManagedSHA256:   SHA256Hex([]byte(tomlRes.Content)),
		ManagedEntries:  tomlRes.ManagedEntries,
	}

	origAuthFlag := authExisted
	if existingManifest != nil {
		if prev, ok := existingManifest.Files["auth.json"]; ok {
			origAuthFlag = prev.OriginalExisted
		}
	}
	m.Files["auth.json"] = FileBackupRecord{
		Private:         true,
		OriginalExisted: origAuthFlag,
		ManagedSHA256:   SHA256Hex(authRes.Data),
		ManagedEntries:  authRes.ManagedEntries,
	}

	if err := WriteManifest(backupDir, &m); err != nil {
		RollbackFile(configPath, origConfig, configExisted, false)
		RollbackFile(authPath, origAuth, authExisted, true)
		return nil, fmt.Errorf("写入恢复清单失败：%w", err)
	}
	cleanupBackupDir = false

	return &WriteResult{
		WrittenPaths:    []string{configPath, authPath},
		BackupDir:       backupDir,
		Warnings:        warnings,
		AppliedDefaults: tomlRes.AppliedDefaults,
	}, nil
}

type codexRestorePlan struct {
	backupKey string
	isJSON    bool
	jsonPlan  *JSONRestorePlan
	tomlPlan  *tomlRestorePlan
}

type tomlRestoreAction string

const (
	tomlRestoreSnapshot tomlRestoreAction = "snapshot"
	tomlRestoreDelete   tomlRestoreAction = "delete"
	tomlRestoreSurgical tomlRestoreAction = "surgical"
	tomlRestoreNoop     tomlRestoreAction = "noop"
)

type tomlRestorePlan struct {
	backupKey  string
	targetPath string
	action     tomlRestoreAction
	data       []byte
}

// PlanRestore performs Phase 1 (read-only manifest validation, tamper checking, and
// surgical restore planning) for config.toml and auth.json without mutating disk.
// The returned commit closure executes Phase 2 (applying all planned writes/deletes
// and removing the backup directory).
func (w *CodexWriter) PlanRestore(opts RestoreOptions) (func() error, error) {
	backupDir := w.BackupDir()
	m, err := ReadManifest(backupDir)
	if err != nil {
		return nil, &ui.UserError{
			Title: "未找到可还原的 Codex 配置备份",
			Cause: fmt.Sprintf("目录 %s 中不存在有效的恢复清单。", backupDir),
			Fix:   []string{"如果你此前未通过 agent-onboard 写入过配置，无需还原。"},
			Err:   err,
		}
	}

	keys := make([]string, 0, len(m.Files))
	for k := range m.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// Phase 1: pre-check and build all restore plans without mutating disk.
	plans := make([]codexRestorePlan, 0, len(keys))
	for _, name := range keys {
		rec := m.Files[name]
		if isPrivateConfigFile(name) {
			rec.Private = true
		}

		if strings.EqualFold(filepath.Ext(name), ".json") {
			if !opts.Force && m.SchemaVersion < ManifestSchemaV2 {
				if err := checkLegacyV1Unchanged(w.Home, name, rec); err != nil {
					return nil, err
				}
			}
			jp, err := PlanJSONRestore(backupDir, w.Home, name, rec, m.SchemaVersion, opts.Force)
			if err != nil {
				return nil, err
			}
			plans = append(plans, codexRestorePlan{
				backupKey: name,
				isJSON:    true,
				jsonPlan:  jp,
			})
			continue
		}

		tp, err := planCodexTOMLRestore(backupDir, w.Home, name, rec, m.SchemaVersion, opts.Force)
		if err != nil {
			return nil, err
		}
		plans = append(plans, codexRestorePlan{
			backupKey: name,
			isJSON:    false,
			tomlPlan:  tp,
		})
	}

	commit := func() error {
		// Phase 2: execute all pre-verified restore plans.
		for _, p := range plans {
			if p.isJSON {
				if err := ExecuteJSONRestorePlan(p.jsonPlan); err != nil {
					return err
				}
			} else {
				if err := executeTOMLRestorePlan(p.tomlPlan); err != nil {
					return err
				}
			}
		}
		_ = state.RemoveAllWithRetry(backupDir)
		return nil
	}
	return commit, nil
}

// Restore reverts config.toml and auth.json using a two-phase plan/execute flow:
//   - Force == true: unconditional snapshot restore (or delete for newly created files).
//   - Unchanged whole file: byte-exact fast path back to original snapshot (or delete).
//   - External additions only (manifest v2): surgically removes/reverts managed entries while
//     preserving unmanaged sections/keys/comments (e.g., Codex-added [windows]/[projects.*]
//     or auth.json tokens) and skipping user-upgraded set_if_absent defaults; deletes newly
//     created files that become empty.
//   - Tampered core overwrite entries or legacy manifest v1 drift: strictly blocks without --force.
func (w *CodexWriter) Restore(opts RestoreOptions) error {
	commit, err := w.PlanRestore(opts)
	if err != nil {
		return err
	}
	return commit()
}

// ReadCurrent reads the active Codex connection settings from config.toml (and auth.json).
func (w *CodexWriter) ReadCurrent() (*CurrentConfig, error) {
	configPath := filepath.Join(w.Home, "config.toml")
	raw, exists, err := ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf("读取 config.toml 失败：%w", err)
	}
	if !exists {
		return nil, &ui.UserError{
			Title: "未找到 Codex 配置文件",
			Cause: fmt.Sprintf("文件 %s 不存在。", configPath),
			Fix:   []string{"请先运行 agent-onboard 或 agent-onboard configure 完成配置。"},
		}
	}

	doc, err := parseCodexTOMLDoc(raw, "config.toml")
	if err != nil {
		return nil, err
	}

	model, _ := doc["model"].(string)
	providerID, _ := doc["model_provider"].(string)
	if strings.TrimSpace(providerID) == "" {
		providerID = CodexProviderID
	}

	var baseURL, bearerToken string
	if providers, ok := doc["model_providers"].(map[string]any); ok {
		if sec, ok := providers[providerID].(map[string]any); ok {
			if v, ok := sec["base_url"].(string); ok {
				baseURL = strings.TrimSpace(v)
			}
			if v, ok := sec["experimental_bearer_token"].(string); ok {
				bearerToken = strings.TrimSpace(v)
			}
		}
	}

	cfg := &CurrentConfig{
		Model:   strings.TrimSpace(model),
		BaseURL: baseURL,
	}
	if bearerToken != "" {
		// Backward-compatible read if the user manually configured experimental_bearer_token.
		cfg.APIKey = bearerToken
	} else {
		authRaw, authExists, err := ReadOptional(filepath.Join(w.Home, "auth.json"))
		if err != nil {
			return nil, fmt.Errorf("读取 auth.json 失败：%w", err)
		}
		if authExists {
			var authMap map[string]any
			if err := json.Unmarshal(StripUTF8BOM(authRaw), &authMap); err == nil {
				if v, ok := authMap["OPENAI_API_KEY"].(string); ok {
					cfg.APIKey = strings.TrimSpace(v)
				}
			}
		}
	}

	if cfg.BaseURL == "" || cfg.Model == "" || cfg.APIKey == "" {
		return nil, &ui.UserError{
			Title: "Codex 配置不完整，无法执行验活",
			Cause: "未能从 config.toml / auth.json 中同时读取到接口地址、模型和 API Key。",
			Fix:   []string{"请重新运行 agent-onboard configure 补齐配置。"},
		}
	}
	return cfg, nil
}

// MergeConfigTOML updates only model, model_provider, and [model_providers.custom]
// (and, when opts.TargetOS == "windows", sets [windows] sandbox = "unelevated" if absent)
// while preserving all user comments and unrelated settings, and validates the output TOML.
func MergeConfigTOML(original []byte, opts WriteOptions) (string, error) {
	res, err := mergeCodexTOML(original, opts, nil)
	if err != nil {
		return "", err
	}
	return res.Content, nil
}

// MergeAuthJSON updates only OPENAI_API_KEY inside ~/.codex/auth.json while preserving other keys.
func MergeAuthJSON(original []byte, apiKey string) ([]byte, error) {
	res, err := ApplyJSONPatch(
		original,
		"auth.json",
		[]JSONPatchOp{
			{
				Path:   "OPENAI_API_KEY",
				Policy: PolicyOverwrite,
				Value:  apiKey,
			},
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return res.Data, nil
}

type codexTOMLMergeResult struct {
	Content         string
	ManagedEntries  []ManagedEntry
	AppliedDefaults []string
}

func mergeCodexTOML(original []byte, opts WriteOptions, prevRecord *FileBackupRecord) (*codexTOMLMergeResult, error) {
	origDoc, err := parseCodexTOMLDoc(original, "config.toml")
	if err != nil {
		return nil, err
	}

	// Pre-validate managed table types in existing document.
	if rawMP, exists := origDoc["model_providers"]; exists {
		mpMap, ok := rawMP.(map[string]any)
		if !ok || mpMap == nil {
			return nil, &ui.UserError{
				Title: "检测到复杂 model_providers TOML 结构，已停止自动修改",
				Cause: "现有 config.toml 中的 model_providers 不是标准表结构，无法安全写入配置。",
				Fix:   []string{"请先检查并手动修正 config.toml 中的 model_providers 定义后重试。"},
			}
		}
		if rawCustom, hasCustom := mpMap[CodexProviderID]; hasCustom {
			if _, ok := rawCustom.(map[string]any); !ok {
				return nil, &ui.UserError{
					Title: "检测到复杂 model_providers.custom TOML 结构，已停止自动修改",
					Cause: "现有 config.toml 中的 model_providers.custom 不是标准表结构，无法安全写入配置。",
					Fix:   []string{"请先检查并手动修正 config.toml 中的 model_providers.custom 定义后重试。"},
				}
			}
		}
	}

	wantWindowsSandbox := isWindowsTargetOS(opts.TargetOS)
	var hasOrigWindowsSandbox bool
	var hasOrigWindowsTable bool
	if wantWindowsSandbox {
		_, hasOrigWindowsSandbox, err = getTOMLPath(origDoc, CodexWindowsSandboxDefaultKey)
		if err != nil {
			return nil, err
		}
		_, hasOrigWindowsTable = origDoc["windows"]
	}

	prevByPath := map[string]ManagedEntry{}
	if prevRecord != nil {
		for _, e := range prevRecord.ManagedEntries {
			prevByPath[e.Path] = e
		}
	}

	normalized := strings.ReplaceAll(string(StripUTF8BOM(original)), "\r\n", "\n")
	var lines []string
	if strings.TrimSpace(normalized) != "" {
		lines = strings.Split(normalized, "\n")
	}

	var root, rest []string
	var managedTrailing []string
	flushManagedTrailing := func() {
		hasComment := false
		for _, tl := range managedTrailing {
			if strings.HasPrefix(strings.TrimSpace(tl), "#") {
				hasComment = true
				break
			}
		}
		if hasComment {
			start := 0
			for start < len(managedTrailing) && strings.TrimSpace(managedTrailing[start]) == "" {
				start++
			}
			trailing := managedTrailing[start:]
			if len(rest) > 0 && strings.TrimSpace(rest[len(rest)-1]) != "" {
				rest = append(rest, "")
			}
			rest = append(rest, trailing...)
		}
		managedTrailing = nil
	}
	section := ""
	seenSection := false
	inMultiline := "" // `"""` or `'''` when inside a multiline string value
	foundWindowsHeader := false
	hasWindowsInlineOrDotted := false
	windowsSectionIdx := -1 // index in rest where [windows] section header was appended

	for _, line := range lines {
		if inMultiline != "" {
			if !isManagedSection(section) {
				if seenSection {
					rest = append(rest, line)
				} else {
					root = append(root, line)
				}
			}
			inMultiline = advanceMultilineState(line, inMultiline)
			continue
		}

		headerName, isArray, isHeader := parseTOMLHeader(line)
		if isHeader {
			section = headerName
			if isArray {
				// Array-of-tables header [[foo]]; never treat as managed table.
				section = "[[" + headerName + "]]"
			}
			if !isArray && isManagedSection(section) {
				managedTrailing = nil
				continue
			}
			flushManagedTrailing()
			seenSection = true
			if !isArray && section == "windows" {
				foundWindowsHeader = true
				windowsSectionIdx = len(rest)
			}
			rest = append(rest, line)
			continue
		}

		if isManagedSection(section) {
			if _, rawVal, ok := parseTOMLKeyValue(line); ok {
				managedTrailing = nil
				inMultiline = detectOpenMultiline(rawVal)
			} else if trimmed := strings.TrimSpace(line); trimmed == "" || strings.HasPrefix(trimmed, "#") {
				managedTrailing = append(managedTrailing, line)
			} else {
				managedTrailing = nil
			}
			continue
		}

		key, rawVal, hasKV := parseTOMLKeyValue(line)
		if hasKV {
			if section == "" && (key == "windows" || strings.HasPrefix(key, "windows.")) {
				hasWindowsInlineOrDotted = true
			}
			// Detect inline-table / dotted-key conflicts on managed provider block.
			if section == "" && (key == "model_providers" || key == "model_providers."+CodexProviderID || strings.HasPrefix(key, "model_providers."+CodexProviderID+".")) {
				return nil, &ui.UserError{
					Title: "检测到复杂内联表或点分键 TOML 配置，已停止自动修改",
					Cause: fmt.Sprintf("现有 config.toml 中使用了 %s 定义模型服务商，为避免破坏原文件结构已拒绝猜测修改。", key),
					Fix:   []string{"请手动将 model_providers 改为标准 [model_providers.custom] 区块后重试。"},
				}
			}
			if section == "model_providers" && (key == CodexProviderID || strings.HasPrefix(key, CodexProviderID+".")) {
				return nil, &ui.UserError{
					Title: "检测到复杂内联表或点分键 TOML 配置，已停止自动修改",
					Cause: fmt.Sprintf("现有 config.toml 的 [model_providers] 中使用了 %s，为避免破坏原文件结构已拒绝猜测修改。", key),
					Fix:   []string{"请手动将其改为标准 [model_providers.custom] 区块后重试。"},
				}
			}
			if section == "" && (key == "model" || key == "model_provider") {
				if hasMultilineDelimiter(rawVal) || detectOpenMultiline(rawVal) != "" {
					return nil, &ui.UserError{
						Title: "检测到复杂多行 TOML 配置，已停止自动修改",
						Cause: "现有 config.toml 中的 model / model_provider 使用了多行字符串格式，为避免破坏原文件已拒绝猜测修改。",
						Fix:   []string{"请先手动清理 config.toml 中的多行 model / model_provider 定义后重试。"},
					}
				}
				continue
			}
			inMultiline = detectOpenMultiline(rawVal)
		}

		if seenSection {
			rest = append(rest, line)
		} else {
			root = append(root, line)
		}
	}
	flushManagedTrailing()

	// If Windows Set-if-Absent needs to insert sandbox into an existing `windows` table:
	// - Explicit `[windows]` header present: insert in-place at section end.
	// - Top-level inline table (`windows = { ... }`) or dotted key (`windows.foo = ...`):
	//   TOML 1.0 forbids opening `[windows]` afterwards -> fail closed.
	// - Only sub-tables like `[windows.extra]` existed (no `[windows]` header and no
	//   top-level inline/dotted `windows` key): TOML 1.0 allows appending `[windows]`.
	applySandbox := wantWindowsSandbox && !hasOrigWindowsSandbox
	windowsSectionCreated := false
	if applySandbox {
		if hasOrigWindowsTable {
			if foundWindowsHeader && windowsSectionIdx >= 0 {
				rest = insertKeyIntoSection(rest, windowsSectionIdx, fmt.Sprintf("sandbox = %s", tomlQuoteString(codexWindowsSandboxDefaultVal)))
				windowsSectionCreated = false
			} else if hasWindowsInlineOrDotted {
				return nil, &ui.UserError{
					Title: "检测到复杂 [windows] TOML 结构，已停止自动修改",
					Cause: "现有 config.toml 使用了内联表或点分键定义 windows 配置，无法在不破坏语法的前提下自动补充 sandbox = \"unelevated\"。",
					Fix: []string{
						"请手动将 config.toml 中的 windows 配置改为标准 [windows] 区块，或自行补充 sandbox = \"unelevated\" 后重试。",
					},
				}
			} else {
				windowsSectionCreated = true
			}
		} else {
			windowsSectionCreated = true
		}
	}

	// Trim trailing blank lines from root to avoid accumulating empty lines on repeated runs.
	for len(root) > 0 && strings.TrimSpace(root[len(root)-1]) == "" {
		root = root[:len(root)-1]
	}

	block := []string{
		fmt.Sprintf("model = %s", tomlQuoteString(opts.Model)),
		fmt.Sprintf("model_provider = %s", tomlQuoteString(CodexProviderID)),
		"",
		"[model_providers." + CodexProviderID + "]",
		fmt.Sprintf("name = %s", tomlQuoteString(CodexProviderID)),
		fmt.Sprintf("base_url = %s", tomlQuoteString(opts.BaseURL)),
		`wire_api = "responses"`,
		"requires_openai_auth = true",
	}

	out := append([]string{}, root...)
	if len(out) > 0 {
		out = append(out, "")
	}
	out = append(out, block...)
	if len(rest) > 0 {
		for len(rest) > 0 && strings.TrimSpace(rest[0]) == "" {
			rest = rest[1:]
		}
		for len(rest) > 0 && strings.TrimSpace(rest[len(rest)-1]) == "" {
			rest = rest[:len(rest)-1]
		}
		if len(rest) > 0 {
			out = append(out, "")
			out = append(out, rest...)
		}
	}
	if applySandbox && windowsSectionCreated {
		out = append(out,
			"",
			"[windows]",
			fmt.Sprintf("sandbox = %s", tomlQuoteString(codexWindowsSandboxDefaultVal)),
		)
	}

	rendered := strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"

	// Fail-Closed TOML syntax gate before returning or touching disk.
	if err := ValidateTOML([]byte(rendered)); err != nil {
		return nil, &ui.UserError{
			Title: "合并后的 config.toml 未通过 TOML 语法校验，已取消写入",
			Cause: err.Error(),
			Fix:   []string{"请检查现有 config.toml 是否包含非标准或冲突的 TOML 结构后重试。"},
			Err:   err,
		}
	}

	newDoc, err := parseCodexTOMLDoc([]byte(rendered), "config.toml")
	if err != nil {
		return nil, err
	}

	var managedEntries []ManagedEntry
	var appliedDefaults []string

	addOverwriteEntry := func(path string, isSection bool) error {
		val, found, err := getTOMLPath(newDoc, path)
		if err != nil || !found {
			return fmt.Errorf("校验写入后的 %s 失败", path)
		}
		hash, err := CanonicalJSONSHA256(path, val)
		if err != nil {
			return err
		}
		_, preExisted, _ := getTOMLPath(origDoc, path)
		sectionCreated := isSection && !preExisted
		if prev, ok := prevByPath[path]; ok {
			preExisted = prev.PreExisted
			sectionCreated = prev.SectionCreated
		}
		managedEntries = append(managedEntries, ManagedEntry{
			Path:           path,
			Policy:         PolicyOverwrite,
			PreExisted:     preExisted,
			SectionCreated: sectionCreated,
			WrittenSHA256:  hash,
		})
		return nil
	}

	if err := addOverwriteEntry("model", false); err != nil {
		return nil, err
	}
	if err := addOverwriteEntry("model_provider", false); err != nil {
		return nil, err
	}
	if err := addOverwriteEntry("model_providers."+CodexProviderID, true); err != nil {
		return nil, err
	}

	if applySandbox {
		val, found, err := getTOMLPath(newDoc, CodexWindowsSandboxDefaultKey)
		if err != nil || !found {
			return nil, fmt.Errorf("校验写入后的 %s 失败", CodexWindowsSandboxDefaultKey)
		}
		hash, err := CanonicalJSONSHA256(CodexWindowsSandboxDefaultKey, val)
		if err != nil {
			return nil, err
		}
		entry := ManagedEntry{
			Path:           CodexWindowsSandboxDefaultKey,
			Policy:         PolicySetIfAbsent,
			PreExisted:     false,
			SectionCreated: windowsSectionCreated,
			WrittenSHA256:  hash,
		}
		if prev, ok := prevByPath[CodexWindowsSandboxDefaultKey]; ok {
			entry.PreExisted = prev.PreExisted
			entry.SectionCreated = prev.SectionCreated || entry.SectionCreated
		}
		managedEntries = append(managedEntries, entry)
		appliedDefaults = append(appliedDefaults, CodexWindowsSandboxDefaultKey)
	} else if prev, ok := prevByPath[CodexWindowsSandboxDefaultKey]; ok && prev.Policy == PolicySetIfAbsent {
		// Preserve management of a previously set_if_absent sandbox ONLY if it is still
		// untouched since our write; if the user upgraded/changed it (e.g. elevated),
		// automatically release management so future Restore never touches it.
		if curVal, found, err := getTOMLPath(newDoc, CodexWindowsSandboxDefaultKey); err == nil && found {
			if curHash, err := CanonicalJSONSHA256(CodexWindowsSandboxDefaultKey, curVal); err == nil && curHash == prev.WrittenSHA256 {
				managedEntries = append(managedEntries, prev)
			}
		}
	}

	return &codexTOMLMergeResult{
		Content:         rendered,
		ManagedEntries:  managedEntries,
		AppliedDefaults: appliedDefaults,
	}, nil
}

// insertKeyIntoSection inserts keyLine at the end of the TOML section starting at sectionHeaderIdx,
// right before any trailing blank lines and before the next section header.
func insertKeyIntoSection(rest []string, sectionHeaderIdx int, keyLine string) []string {
	endIdx := len(rest)
	lastContentEnd := sectionHeaderIdx + 1
	inMultiline := ""
	for i := sectionHeaderIdx + 1; i < len(rest); i++ {
		if inMultiline != "" {
			inMultiline = advanceMultilineState(rest[i], inMultiline)
			lastContentEnd = i + 1
			continue
		}
		if _, _, isHeader := parseTOMLHeader(rest[i]); isHeader {
			endIdx = i
			break
		}
		if _, rawVal, ok := parseTOMLKeyValue(rest[i]); ok {
			inMultiline = detectOpenMultiline(rawVal)
		}
		trimmed := strings.TrimSpace(rest[i])
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			lastContentEnd = i + 1
		}
	}
	insertAt := endIdx
	if endIdx < len(rest) {
		insertAt = lastContentEnd
	} else {
		for insertAt > sectionHeaderIdx+1 && strings.TrimSpace(rest[insertAt-1]) == "" {
			insertAt--
		}
	}
	updated := make([]string, 0, len(rest)+1)
	updated = append(updated, rest[:insertAt]...)
	updated = append(updated, keyLine)
	updated = append(updated, rest[insertAt:]...)
	return updated
}

func planCodexTOMLRestore(backupDir, home, backupKey string, rec FileBackupRecord, schemaVersion int, force bool) (*tomlRestorePlan, error) {
	targetPath, err := ResolveTargetPath(home, backupKey, rec)
	if err != nil {
		return nil, err
	}
	plan := &tomlRestorePlan{
		backupKey:  backupKey,
		targetPath: targetPath,
	}

	readBackup := func() ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(backupDir, backupKey))
		if err != nil {
			return nil, fmt.Errorf("读取备份文件 %s 失败：%w", backupKey, err)
		}
		return b, nil
	}

	// Branch 1: --force full snapshot rollback.
	if force {
		if rec.OriginalExisted {
			data, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.action = tomlRestoreSnapshot
			plan.data = data
		} else {
			plan.action = tomlRestoreDelete
		}
		return plan, nil
	}

	current, exists, err := ReadOptional(targetPath)
	if err != nil {
		return nil, fmt.Errorf("检查 %s 失败：%w", backupKey, err)
	}
	if !exists {
		if rec.OriginalExisted {
			data, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.action = tomlRestoreSnapshot
			plan.data = data
		} else {
			plan.action = tomlRestoreNoop
		}
		return plan, nil
	}

	// Branch 2: whole-file unchanged byte-exact fast path.
	if rec.ManagedSHA256 != "" && SHA256Hex(current) == rec.ManagedSHA256 {
		if rec.OriginalExisted {
			data, err := readBackup()
			if err != nil {
				return nil, err
			}
			plan.action = tomlRestoreSnapshot
			plan.data = data
		} else {
			plan.action = tomlRestoreDelete
		}
		return plan, nil
	}

	// Branch 3a: legacy manifest v1 strictly blocks with improved guidance.
	if schemaVersion < ManifestSchemaV2 || len(rec.ManagedEntries) == 0 {
		return nil, legacyV1TamperError(backupKey)
	}

	// Branch 3b: manifest v2 surgical rollback.
	curDoc, err := parseCodexTOMLDoc(current, backupKey)
	if err != nil {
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

	ops := make([]tomlRevertOp, 0, len(rec.ManagedEntries))
	needBackup := false

	for _, entry := range rec.ManagedEntries {
		curVal, found, err := getTOMLPath(curDoc, entry.Path)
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
				needBackup = true
				ops = append(ops, tomlRevertOp{entry: entry, action: "restore"})
			} else {
				ops = append(ops, tomlRevertOp{entry: entry, action: "delete"})
			}

		case PolicySetIfAbsent:
			if !found {
				ops = append(ops, tomlRevertOp{entry: entry, action: "skip"})
				continue
			}
			if curHash != entry.WrittenSHA256 {
				// User or Codex upgraded/changed a set-if-absent default (e.g. unelevated -> elevated):
				// preserve the new value untouched.
				ops = append(ops, tomlRevertOp{entry: entry, action: "skip"})
				continue
			}
			if entry.PreExisted {
				needBackup = true
				ops = append(ops, tomlRevertOp{entry: entry, action: "restore"})
			} else {
				ops = append(ops, tomlRevertOp{entry: entry, action: "delete"})
			}

		default:
			return nil, fmt.Errorf("未知的托管策略 %q（文件 %s，路径 %s）", entry.Policy, backupKey, entry.Path)
		}
	}

	var origBytes []byte
	var origDoc map[string]any
	var origElems extractedTOMLElements
	if needBackup {
		origBytes, err = readBackup()
		if err != nil {
			return nil, err
		}
		origDoc, err = parseCodexTOMLDoc(origBytes, backupKey+"（备份）")
		if err != nil {
			return nil, &ui.UserError{
				Title: fmt.Sprintf("无法解析 %s 的备份快照，已停止精准还原", backupKey),
				Cause: err.Error(),
				Fix:   []string{"如确定要强制恢复原始备份文件，请附加 --force 参数重试。"},
				Err:   err,
			}
		}
		origElems = extractTOMLElements(origBytes)
	}

	opByPath := map[string]tomlRevertOp{}
	for _, op := range ops {
		opByPath[op.entry.Path] = op
	}

	edited, err := applySurgicalTOMLRevert(current, opByPath, origDoc, origElems, backupKey)
	if err != nil {
		return nil, err
	}

	if !rec.OriginalExisted && strings.TrimSpace(edited) == "" {
		plan.action = tomlRestoreDelete
		return plan, nil
	}

	// Final Fail-Closed verification gate on the surgically edited TOML.
	if err := ValidateTOML([]byte(edited)); err != nil {
		return nil, &ui.UserError{
			Title: fmt.Sprintf("精准撤回 %s 后未能通过 TOML 语法校验，已停止还原", backupKey),
			Cause: err.Error(),
			Fix:   []string{"请先核对文件结构；如确定要强制覆盖还原为备份快照，请附加 --force 参数重试。"},
			Err:   err,
		}
	}

	editedDoc, err := parseCodexTOMLDoc([]byte(edited), backupKey)
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		val, found, err := getTOMLPath(editedDoc, op.entry.Path)
		if err != nil {
			return nil, surgicalFailClosedError(backupKey, op.entry.Path, err)
		}
		switch op.action {
		case "delete":
			if found {
				return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("撤回后仍残留受管配置项"))
			}
		case "restore":
			origVal, origFound, err := getTOMLPath(origDoc, op.entry.Path)
			if err != nil {
				return nil, surgicalFailClosedError(backupKey, op.entry.Path, err)
			}
			if origFound {
				if !found {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("未能恢复原始配置项"))
				}
				gotH, err1 := CanonicalJSONSHA256(op.entry.Path, val)
				wantH, err2 := CanonicalJSONSHA256(op.entry.Path, origVal)
				if err1 != nil || err2 != nil || gotH != wantH {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("恢复后的值与原始备份不一致"))
				}
			}
		case "skip":
			if curVal, curFound, err := getTOMLPath(curDoc, op.entry.Path); err == nil && curFound {
				if !found {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("未能保留用户修改后的配置项"))
				}
				gotH, err1 := CanonicalJSONSHA256(op.entry.Path, val)
				wantH, err2 := CanonicalJSONSHA256(op.entry.Path, curVal)
				if err1 != nil || err2 != nil || gotH != wantH {
					return nil, surgicalFailClosedError(backupKey, op.entry.Path, errors.New("保留项与当前值不一致"))
				}
			}
		}
	}

	plan.action = tomlRestoreSurgical
	plan.data = []byte(edited)
	return plan, nil
}

func executeTOMLRestorePlan(plan *tomlRestorePlan) error {
	if plan == nil || plan.action == tomlRestoreNoop {
		return nil
	}
	switch plan.action {
	case tomlRestoreDelete:
		if err := os.Remove(plan.targetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("清理新建文件 %s 失败：%w", plan.backupKey, err)
		}
		return nil
	case tomlRestoreSnapshot, tomlRestoreSurgical:
		if err := os.MkdirAll(filepath.Dir(plan.targetPath), 0o700); err != nil {
			return fmt.Errorf("创建目标目录失败：%w", err)
		}
		if err := WriteFileAtomic(plan.targetPath, plan.data, 0o600); err != nil {
			return fmt.Errorf("还原 %s 失败：%w", plan.backupKey, err)
		}
		return nil
	default:
		return fmt.Errorf("不支持的 TOML 恢复动作：%q", plan.action)
	}
}

type extractedTOMLElements struct {
	modelLine         string
	modelComplex      bool
	providerLine      string
	providerComplex   bool
	customSection     []string
	hasCustomSection  bool
	customSectionCmpl bool
}

func extractTOMLElements(raw []byte) extractedTOMLElements {
	var res extractedTOMLElements
	normalized := strings.ReplaceAll(string(StripUTF8BOM(raw)), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	section := ""
	inMultiline := ""
	collectingCustom := false
	lastCustomContentLen := 0

	for _, line := range lines {
		if inMultiline != "" {
			if collectingCustom {
				res.customSection = append(res.customSection, line)
				lastCustomContentLen = len(res.customSection)
			}
			inMultiline = advanceMultilineState(line, inMultiline)
			continue
		}

		headerName, isArray, isHeader := parseTOMLHeader(line)
		if isHeader {
			collectingCustom = false
			if isArray {
				section = "[[" + headerName + "]]"
				continue
			}
			section = headerName
			if isManagedSection(section) {
				res.hasCustomSection = true
				collectingCustom = true
				res.customSection = append(res.customSection, line)
				lastCustomContentLen = len(res.customSection)
			}
			continue
		}

		if collectingCustom {
			res.customSection = append(res.customSection, line)
			if _, rawVal, ok := parseTOMLKeyValue(line); ok {
				inMultiline = detectOpenMultiline(rawVal)
				lastCustomContentLen = len(res.customSection)
			} else if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				lastCustomContentLen = len(res.customSection)
			}
			continue
		}

		key, rawVal, hasKV := parseTOMLKeyValue(line)
		if !hasKV {
			continue
		}
		if section == "" {
			switch key {
			case "model":
				if hasMultilineDelimiter(rawVal) || detectOpenMultiline(rawVal) != "" {
					res.modelComplex = true
				} else {
					res.modelLine = line
				}
			case "model_provider":
				if hasMultilineDelimiter(rawVal) || detectOpenMultiline(rawVal) != "" {
					res.providerComplex = true
				} else {
					res.providerLine = line
				}
			default:
				if key == "model_providers" || key == "model_providers."+CodexProviderID || strings.HasPrefix(key, "model_providers."+CodexProviderID+".") {
					res.customSectionCmpl = true
				}
			}
		} else if section == "model_providers" && (key == CodexProviderID || strings.HasPrefix(key, CodexProviderID+".")) {
			res.customSectionCmpl = true
		}
		inMultiline = detectOpenMultiline(rawVal)
	}

	res.customSection = res.customSection[:lastCustomContentLen]
	return res
}

type tomlRevertOp struct {
	entry  ManagedEntry
	action string // "delete", "restore", "skip"
}

func applySurgicalTOMLRevert(
	current []byte,
	opByPath map[string]tomlRevertOp,
	origDoc map[string]any,
	origElems extractedTOMLElements,
	backupKey string,
) (string, error) {
	// Pre-check that every "restore" op has a safe non-complex original representation.
	if op, ok := opByPath["model"]; ok && op.action == "restore" {
		if origElems.modelComplex || origElems.modelLine == "" {
			if origVal, found, _ := getTOMLPath(origDoc, "model"); found {
				if s, ok := origVal.(string); ok && !origElems.modelComplex {
					origElems.modelLine = fmt.Sprintf("model = %s", tomlQuoteString(s))
				} else {
					return "", surgicalFailClosedError(backupKey, "model", errors.New("原始配置中的 model 为复杂结构，无法安全行级回填"))
				}
			}
		}
	}
	if op, ok := opByPath["model_provider"]; ok && op.action == "restore" {
		if origElems.providerComplex || origElems.providerLine == "" {
			if origVal, found, _ := getTOMLPath(origDoc, "model_provider"); found {
				if s, ok := origVal.(string); ok && !origElems.providerComplex {
					origElems.providerLine = fmt.Sprintf("model_provider = %s", tomlQuoteString(s))
				} else {
					return "", surgicalFailClosedError(backupKey, "model_provider", errors.New("原始配置中的 model_provider 为复杂结构，无法安全行级回填"))
				}
			}
		}
	}
	customPath := "model_providers." + CodexProviderID
	if op, ok := opByPath[customPath]; ok && op.action == "restore" {
		if origElems.customSectionCmpl || !origElems.hasCustomSection {
			return "", surgicalFailClosedError(backupKey, customPath, errors.New("原始配置中的 model_providers.custom 使用了复杂内联表或点分键结构，无法安全行级回填"))
		}
	}

	normalized := strings.ReplaceAll(string(StripUTF8BOM(current)), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var out []string
	section := ""
	inMultiline := ""
	customHandled := false

	// Track [windows] section buffered lines so we can prune empty [windows] header if SectionCreated == true.
	inWindowsBuf := false
	windowsHeaderLine := ""
	var windowsBody []string
	sandboxRemoved := false

	flushWindows := func() {
		if !inWindowsBuf {
			return
		}
		inWindowsBuf = false
		op, hasSandboxOp := opByPath[CodexWindowsSandboxDefaultKey]
		pruneHeader := hasSandboxOp && op.action == "delete" && op.entry.SectionCreated
		if pruneHeader {
			hasKeyLine := false
			for _, bl := range windowsBody {
				trimmed := strings.TrimSpace(bl)
				if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
					hasKeyLine = true
					break
				}
			}
			if !hasKeyLine {
				// Drop the [windows] header we created while still preserving any
				// user comments that happened to follow it.
				out = append(out, windowsBody...)
				windowsHeaderLine = ""
				windowsBody = nil
				return
			}
		}
		out = append(out, windowsHeaderLine)
		out = append(out, windowsBody...)
		windowsHeaderLine = ""
		windowsBody = nil
	}

	for _, line := range lines {
		if inMultiline != "" {
			if !isManagedSection(section) {
				if inWindowsBuf {
					windowsBody = append(windowsBody, line)
				} else {
					out = append(out, line)
				}
			}
			inMultiline = advanceMultilineState(line, inMultiline)
			continue
		}

		headerName, isArray, isHeader := parseTOMLHeader(line)
		if isHeader {
			flushWindows()
			if isArray {
				section = "[[" + headerName + "]]"
				out = append(out, line)
				continue
			}
			section = headerName
			if isManagedSection(section) {
				if op, ok := opByPath[customPath]; ok {
					if op.action == "restore" && !customHandled {
						out = append(out, origElems.customSection...)
						customHandled = true
					}
					continue
				}
			}
			if section == "windows" {
				if op, ok := opByPath[CodexWindowsSandboxDefaultKey]; ok && op.action == "delete" {
					inWindowsBuf = true
					windowsHeaderLine = line
					windowsBody = nil
					continue
				}
			}
			out = append(out, line)
			continue
		}

		if isManagedSection(section) {
			if _, ok := opByPath[customPath]; ok {
				if _, rawVal, hasKV := parseTOMLKeyValue(line); hasKV {
					inMultiline = detectOpenMultiline(rawVal)
					continue
				}
				// Preserve blank lines and user-added standalone comments that appear
				// after/inside the managed section (e.g., comments placed before a
				// user-appended [projects.*] section on Linux/macOS without [windows]).
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					out = append(out, line)
				}
				continue
			}
		}

		key, rawVal, hasKV := parseTOMLKeyValue(line)
		if hasKV {
			if section == "" {
				if op, ok := opByPath[key]; ok && (key == "model" || key == "model_provider") {
					if hasMultilineDelimiter(rawVal) || detectOpenMultiline(rawVal) != "" {
						return "", surgicalFailClosedError(backupKey, key, errors.New("当前配置项使用了多行格式，无法安全撤回"))
					}
					switch op.action {
					case "delete":
						continue
					case "restore":
						if key == "model" {
							out = append(out, origElems.modelLine)
						} else {
							out = append(out, origElems.providerLine)
						}
						continue
					}
				}
			}
			if inWindowsBuf && key == "sandbox" {
				if op, ok := opByPath[CodexWindowsSandboxDefaultKey]; ok && op.action == "delete" {
					if hasMultilineDelimiter(rawVal) || detectOpenMultiline(rawVal) != "" {
						return "", surgicalFailClosedError(backupKey, CodexWindowsSandboxDefaultKey, errors.New("当前 sandbox 使用了多行格式，无法安全撤回"))
					}
					sandboxRemoved = true
					continue
				}
			}
			inMultiline = detectOpenMultiline(rawVal)
		}

		if inWindowsBuf {
			windowsBody = append(windowsBody, line)
		} else {
			out = append(out, line)
		}
	}
	flushWindows()

	// If sandbox was marked for deletion (hash matched) yet wasn't found as a clean line inside [windows]
	// (e.g., rewritten as an inline table `windows = { sandbox = "unelevated" }`), fail closed.
	if op, ok := opByPath[CodexWindowsSandboxDefaultKey]; ok && op.action == "delete" && !sandboxRemoved {
		return "", surgicalFailClosedError(backupKey, CodexWindowsSandboxDefaultKey, errors.New("未在标准 [windows] 区块中找到可安全撤回的 sandbox 行"))
	}

	// Clean up excessive blank lines left by removed entries/sections.
	cleaned := compactTOMLBlankLines(out)
	if len(cleaned) == 0 {
		return "", nil
	}
	return strings.Join(cleaned, "\n") + "\n", nil
}

func compactTOMLBlankLines(lines []string) []string {
	var out []string
	prevBlank := true // trims leading blank lines
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if prevBlank {
				continue
			}
			prevBlank = true
			out = append(out, "")
			continue
		}
		prevBlank = false
		out = append(out, line)
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	return out
}

func resolvePrevConfigRecord(backupDir string, existing *BackupManifest) (*FileBackupRecord, error) {
	if existing == nil {
		return nil, nil
	}
	rec, ok := existing.Files["config.toml"]
	if !ok {
		return nil, nil
	}
	if existing.SchemaVersion >= ManifestSchemaV2 && len(rec.ManagedEntries) > 0 {
		copyRec := rec
		return &copyRec, nil
	}
	// Legacy v1 manifest upgrade path: inspect true pre-onboarding backup (if it existed)
	// so PreExisted / SectionCreated remain accurate when upgrading to v2.
	synthesized := FileBackupRecord{
		OriginalExisted: rec.OriginalExisted,
		ManagedSHA256:   rec.ManagedSHA256,
	}
	var origDoc map[string]any
	if rec.OriginalExisted {
		if raw, err := os.ReadFile(filepath.Join(backupDir, "config.toml")); err == nil {
			origDoc, _ = parseCodexTOMLDoc(raw, "config.toml（备份）")
		}
	}
	if origDoc == nil {
		origDoc = map[string]any{}
	}
	_, modelPre, _ := getTOMLPath(origDoc, "model")
	_, providerPre, _ := getTOMLPath(origDoc, "model_provider")
	_, customPre, _ := getTOMLPath(origDoc, "model_providers."+CodexProviderID)
	synthesized.ManagedEntries = []ManagedEntry{
		{Path: "model", Policy: PolicyOverwrite, PreExisted: modelPre},
		{Path: "model_provider", Policy: PolicyOverwrite, PreExisted: providerPre},
		{Path: "model_providers." + CodexProviderID, Policy: PolicyOverwrite, PreExisted: customPre, SectionCreated: !customPre},
	}
	return &synthesized, nil
}

func resolvePrevAuthRecord(backupDir string, existing *BackupManifest) (*FileBackupRecord, error) {
	if existing == nil {
		return nil, nil
	}
	rec, ok := existing.Files["auth.json"]
	if !ok {
		return nil, nil
	}
	if existing.SchemaVersion >= ManifestSchemaV2 && len(rec.ManagedEntries) > 0 {
		copyRec := rec
		return &copyRec, nil
	}
	// Legacy v1 manifest upgrade path: inspect original backup auth.json (if any).
	var keyPre bool
	if rec.OriginalExisted {
		if raw, err := os.ReadFile(filepath.Join(backupDir, "auth.json")); err == nil {
			if obj, err := ParseJSONObject(raw, "auth.json（备份）"); err == nil {
				_, keyPre, _ = GetJSONPath(obj, "OPENAI_API_KEY")
			}
		}
	}
	return &FileBackupRecord{
		Private:         true,
		OriginalExisted: rec.OriginalExisted,
		ManagedSHA256:   rec.ManagedSHA256,
		ManagedEntries: []ManagedEntry{
			{
				Path:       "OPENAI_API_KEY",
				Policy:     PolicyOverwrite,
				PreExisted: keyPre,
			},
		},
	}, nil
}

func checkLegacyV1Unchanged(home, backupKey string, rec FileBackupRecord) error {
	targetPath, err := ResolveTargetPath(home, backupKey, rec)
	if err != nil {
		return err
	}
	current, exists, err := ReadOptional(targetPath)
	if err != nil {
		return fmt.Errorf("检查 %s 失败：%w", backupKey, err)
	}
	if exists && rec.ManagedSHA256 != "" && SHA256Hex(current) != rec.ManagedSHA256 {
		return legacyV1TamperError(backupKey)
	}
	return nil
}

func legacyV1TamperError(backupKey string) error {
	return &ui.UserError{
		Title: fmt.Sprintf("检测到 %s 已被修改（旧版 v1 备份清单），已停止还原", backupKey),
		Cause: "当前文件内容与 agent-onboard 写入时的校验值不一致（可能是你手动修改过，或 Codex 首次启动自动追加了配置）。旧版 v1 清单不支持字段级精准撤回，为避免覆盖你的改动已中止操作。",
		Fix: []string{
			"如需保留当前改动，无需继续操作。",
			"核对文件确认无需保留新增内容后，可附加 --force 参数强制覆盖还原。",
			"或重新运行 agent-onboard configure 自动升级为新版字段级清单后再执行还原。",
		},
	}
}

func surgicalFailClosedError(backupKey, path string, err error) error {
	return &ui.UserError{
		Title: fmt.Sprintf("无法安全执行 %s 的字段级精准撤回，已停止还原", backupKey),
		Cause: fmt.Sprintf("受管配置项 %s 存在复杂结构或校验异常：%v", path, err),
		Fix: []string{
			"请先检查该文件内容是否需要保留。",
			"如确定要强制覆盖还原为原始备份，请附加 --force 参数重试。",
		},
		Err: err,
	}
}

func isWindowsTargetOS(targetOS string) bool {
	return strings.EqualFold(strings.TrimSpace(targetOS), "windows")
}

func parseCodexTOMLDoc(raw []byte, displayName string) (map[string]any, error) {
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

func getTOMLPath(doc map[string]any, dotPath string) (any, bool, error) {
	parts := strings.Split(dotPath, ".")
	cur := doc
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
				Cause: fmt.Sprintf("现有 config.toml 中的 %s 不是标准表结构，无法安全读写 %s。", strings.Join(parts[:i+1], "."), dotPath),
				Fix:   []string{"请检查现有 config.toml 结构后重试，或备份后移除异常节点。"},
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

func tomlQuoteString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return fmt.Sprintf("%q", s)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func isManagedSection(section string) bool {
	name := strings.Trim(section, "[]")
	return name == "model_providers."+CodexProviderID || strings.HasPrefix(name, "model_providers."+CodexProviderID+".")
}

// stripTOMLInlineComment removes trailing `# ...` comments occurring outside quoted strings.
func stripTOMLInlineComment(line string) string {
	inBasic := false
	inLiteral := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inBasic {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inBasic = false
			}
			continue
		}
		if inLiteral {
			if ch == '\'' {
				inLiteral = false
			}
			continue
		}
		switch ch {
		case '"':
			inBasic = true
		case '\'':
			inLiteral = true
		case '#':
			return line[:i]
		}
	}
	return line
}

// parseTOMLHeader parses a TOML table header `[a.b]` or array-of-tables header `[[a.b]]`.
func parseTOMLHeader(line string) (canonicalName string, isArray bool, ok bool) {
	cleaned := strings.TrimSpace(stripTOMLInlineComment(line))
	if len(cleaned) < 2 || cleaned[0] != '[' {
		return "", false, false
	}
	var inner string
	if strings.HasPrefix(cleaned, "[[") && strings.HasSuffix(cleaned, "]]") && len(cleaned) >= 4 {
		isArray = true
		inner = strings.TrimSpace(cleaned[2 : len(cleaned)-2])
	} else if strings.HasSuffix(cleaned, "]") {
		inner = strings.TrimSpace(cleaned[1 : len(cleaned)-1])
	} else {
		return "", false, false
	}
	name, valid := canonicalizeTOMLKeyPath(inner)
	if !valid {
		return "", false, false
	}
	return name, isArray, true
}

// parseTOMLKeyValue parses a TOML `key = value` line outside comments.
func parseTOMLKeyValue(line string) (canonicalKey string, rawVal string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "[") {
		return "", "", false
	}
	// Find the first '=' outside quotes.
	eqIdx := -1
	inBasic := false
	inLiteral := false
	escaped := false
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if inBasic {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inBasic = false
			}
			continue
		}
		if inLiteral {
			if ch == '\'' {
				inLiteral = false
			}
			continue
		}
		switch ch {
		case '"':
			inBasic = true
		case '\'':
			inLiteral = true
		case '#':
			return "", "", false
		case '=':
			eqIdx = i
		}
		if eqIdx >= 0 {
			break
		}
	}
	if eqIdx <= 0 {
		return "", "", false
	}
	keyPart := strings.TrimSpace(trimmed[:eqIdx])
	valPart := strings.TrimSpace(trimmed[eqIdx+1:])
	canon, valid := canonicalizeTOMLKeyPath(keyPart)
	if !valid {
		return "", "", false
	}
	return canon, valPart, true
}

// canonicalizeTOMLKeyPath parses a dotted TOML key (supporting bare, basic-quoted, and literal-quoted segments).
func canonicalizeTOMLKeyPath(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	var segs []string
	i := 0
	for i < len(raw) {
		for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= len(raw) {
			return "", false
		}
		var seg string
		switch raw[i] {
		case '"':
			start := i
			i++
			escaped := false
			closed := false
			for i < len(raw) {
				if escaped {
					escaped = false
					i++
					continue
				}
				if raw[i] == '\\' {
					escaped = true
					i++
					continue
				}
				if raw[i] == '"' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", false
			}
			if err := json.Unmarshal([]byte(raw[start:i]), &seg); err != nil {
				seg = raw[start+1 : i-1]
			}
		case '\'':
			start := i + 1
			i++
			for i < len(raw) && raw[i] != '\'' {
				i++
			}
			if i >= len(raw) {
				return "", false
			}
			seg = raw[start:i]
			i++
		default:
			start := i
			for i < len(raw) && raw[i] != '.' && raw[i] != ' ' && raw[i] != '\t' {
				i++
			}
			seg = raw[start:i]
			if seg == "" {
				return "", false
			}
		}
		segs = append(segs, seg)
		for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i < len(raw) {
			if raw[i] != '.' {
				return "", false
			}
			i++
			if i >= len(raw) {
				return "", false
			}
		}
	}
	return strings.Join(segs, "."), len(segs) > 0
}

func hasMultilineDelimiter(rawVal string) bool {
	return strings.Contains(rawVal, `"""`) || strings.Contains(rawVal, `'''`)
}

// detectOpenMultiline returns `"""` or `'''` if rawVal opens a TOML multiline string that does not close on the same line.
func detectOpenMultiline(rawVal string) string {
	trimmed := strings.TrimSpace(rawVal)
	for _, delim := range []string{`"""`, `'''`} {
		if strings.HasPrefix(trimmed, delim) {
			rest := trimmed[3:]
			if !closesMultiline(rest, delim) {
				return delim
			}
			return ""
		}
	}
	return ""
}

func advanceMultilineState(line, delim string) string {
	if closesMultiline(line, delim) {
		return ""
	}
	return delim
}

func closesMultiline(s, delim string) bool {
	if delim == `'''` {
		return strings.Contains(s, `'''`)
	}
	// Basic multiline string: ignore escaped quotes.
	escaped := false
	for i := 0; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if strings.HasPrefix(s[i:], `"""`) {
			return true
		}
	}
	return false
}

// rollbackFile is preserved for backward compatibility with internal package tests.
func rollbackFile(path string, original []byte, existed bool) {
	RollbackFile(path, original, existed, isPrivateConfigFile(path))
}

func isPrivateConfigFile(name string) bool {
	return strings.EqualFold(filepath.Base(name), "auth.json")
}
