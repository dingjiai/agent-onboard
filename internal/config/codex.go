package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	CodexProviderID               = "custom"
	CodexWindowsSandboxDefaultKey = "windows.sandbox"
	codexWindowsSandboxDefaultVal = "unelevated"

	codexConfigFileName = "config.toml"
	codexAuthFileName   = "auth.json"

	backupDirName = BackupDirName
	manifestFile  = ManifestFile
)

// codexUserHomeDirFn is a package-level seam defaulting to os.UserHomeDir for isolated tests.
var codexUserHomeDirFn = os.UserHomeDir

// CodexDefaultRules declaratively specifies Codex CLI's out-of-box Set-if-Absent defaults.
var CodexDefaultRules = []DefaultRule{
	{
		Key:        CodexWindowsSandboxDefaultKey,
		FileKey:    codexConfigFileName,
		Path:       []string{"windows", "sandbox"},
		Value:      codexWindowsSandboxDefaultVal,
		Tier:       2,
		TargetOS:   "windows",
		ApplyLabel: "Windows 免管理员沙箱（unelevated，避免首次打开弹出英文选择界面；卸载时自动撤回）",
		KeptLabel:  "检测到你已配置过 Windows 沙箱模式，将保持原样不修改",
		WrapUpNote: "已默认启用免管理员沙箱，首次打开即可直接中文对话（如需更强隔离，后续可用管理员权限重新初始化沙箱）",
	},
}

// CodexCoreTOMLOps builds the core PolicyOverwrite TOML patch operations for Codex CLI.
func CodexCoreTOMLOps(opts WriteOptions) []TOMLPatchOp {
	return []TOMLPatchOp{
		{
			Path:    []string{"model"},
			DotPath: "model",
			Policy:  PolicyOverwrite,
			Value:   opts.Model,
		},
		{
			Path:    []string{"model_provider"},
			DotPath: "model_provider",
			Policy:  PolicyOverwrite,
			Value:   CodexProviderID,
		},
		{
			Path:      []string{"model_providers", CodexProviderID},
			DotPath:   "model_providers." + CodexProviderID,
			Policy:    PolicyOverwrite,
			IsSection: true,
			SectionKV: []TOMLKV{
				{Key: "name", Value: CodexProviderID},
				{Key: "base_url", Value: opts.BaseURL},
				{Key: "wire_api", Value: "responses"},
				{Key: "requires_openai_auth", Value: true},
			},
		},
	}
}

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
	home, err := codexUserHomeDirFn()
	if err != nil {
		return "", fmt.Errorf("无法确定用户主目录：%w", err)
	}
	return filepath.Join(home, ".codex"), nil
}

// NewCodexWriter constructs a CodexWriter targeting home.
func NewCodexWriter(home string) *CodexWriter {
	trimmed := strings.TrimSpace(home)
	if trimmed != "" {
		trimmed = filepath.Clean(trimmed)
	}
	return &CodexWriter{Home: trimmed}
}

func (w *CodexWriter) homeDir() (string, error) {
	if w == nil || strings.TrimSpace(w.Home) == "" {
		return "", errors.New("Codex 配置目录未指定")
	}
	return filepath.Clean(strings.TrimSpace(w.Home)), nil
}

func (w *CodexWriter) ClientID() string { return "codex" }

func (w *CodexWriter) BackupDir() string {
	home, err := w.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, BackupDirName)
}

func (w *CodexWriter) TargetPaths() []string {
	home, err := w.homeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, codexConfigFileName),
		filepath.Join(home, codexAuthFileName),
	}
}

// PreviewDefaults reports the safe out-of-box defaults that CodexWriter.Write will
// apply (or keep untouched if already set) for targetOS.
func (w *CodexWriter) PreviewDefaults(targetOS string) ([]DefaultPreview, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	var cachedDoc map[string]any
	docLoaded := false

	return PreviewDefaultRules(CodexDefaultRules, targetOS, func(rule DefaultRule) (bool, error) {
		if !docLoaded {
			raw, exists, err := ReadOptional(filepath.Join(home, rule.FileKey))
			if err != nil {
				return false, fmt.Errorf("读取 %s 失败：%w", rule.FileKey, err)
			}
			if exists {
				cachedDoc, err = ParseTOMLDoc(raw, rule.FileKey)
				if err != nil {
					return false, err
				}
			} else {
				cachedDoc = map[string]any{}
			}
			docLoaded = true
		}
		_, found, err := GetTOMLPathSegments(cachedDoc, rule.Path)
		return found, err
	})
}

// Write backs up existing files on first touch, losslessly merges connection settings
// and active DefaultRules into config.toml and auth.json, and commits both files plus
// a scoped v2 manifest with owner-private permissions (0600 + non-fatal Windows NTFS DACL).
func (w *CodexWriter) Write(opts WriteOptions) (*WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	opts, err = NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}

	configPath := filepath.Join(home, codexConfigFileName)
	origConfig, configExisted, err := ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", codexConfigFileName, err)
	}

	authPath := filepath.Join(home, codexAuthFileName)
	origAuth, authExisted, err := ReadOptional(authPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", codexAuthFileName, err)
	}

	backupDir := filepath.Join(home, BackupDirName)
	existingManifest, err := ReadExistingManifest(backupDir, "")
	if err != nil {
		return nil, err
	}

	prevConfigRec := resolvePrevCodexConfigRecord(backupDir, existingManifest)
	prevAuthRec := resolvePrevCodexAuthRecord(backupDir, existingManifest)

	tomlOps := append(CodexCoreTOMLOps(opts), BuildDefaultTOMLOps(CodexDefaultRules, codexConfigFileName, opts.TargetOS)...)
	tomlRes, err := PatchTOML(origConfig, codexConfigFileName, tomlOps, prevConfigRec)
	if err != nil {
		return nil, err
	}

	authRes, err := ApplyJSONPatch(
		origAuth,
		codexAuthFileName,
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

	txRes, err := CommitMultiFileTx(MultiFileTxRequest{
		ConfigHome:       home,
		BackupDir:        backupDir,
		ExistingManifest: existingManifest,
		Files: []StagedFileWrite{
			{
				BackupKey:      codexConfigFileName,
				TargetPath:     configPath,
				Scope:          ScopeConfigHome,
				Private:        true,
				OrigData:       origConfig,
				OrigExisted:    configExisted,
				NewData:        tomlRes.Data,
				ManagedEntries: tomlRes.ManagedEntries,
				KeepInManifest: true,
			},
			{
				BackupKey:      codexAuthFileName,
				TargetPath:     authPath,
				Scope:          ScopeConfigHome,
				Private:        true,
				OrigData:       origAuth,
				OrigExisted:    authExisted,
				NewData:        authRes.Data,
				ManagedEntries: authRes.ManagedEntries,
				KeepInManifest: true,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	txRes.AppliedDefaults = tomlRes.AppliedDefaults
	return txRes, nil
}

// PlanRestore performs Phase 1 (read-only manifest validation, tamper checking, and
// surgical restore planning) for config.toml and auth.json without mutating disk.
func (w *CodexWriter) PlanRestore(opts RestoreOptions) (func() error, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	return PlanMultiFileRestore(MultiFileRestoreRequest{
		ClientDisplayName: "Codex",
		ConfigHome:        home,
		BackupDir:         filepath.Join(home, BackupDirName),
		Force:             opts.Force,
		FormatForKey: func(backupKey string) FileFormat {
			if strings.EqualFold(filepath.Ext(backupKey), ".json") {
				return FormatJSON
			}
			return FormatTOML
		},
		DefaultPrivate: func(_ string) bool {
			return true
		},
	})
}

// Restore reverts config.toml and auth.json using a two-phase plan/execute flow.
func (w *CodexWriter) Restore(opts RestoreOptions) error {
	commit, err := w.PlanRestore(opts)
	if err != nil {
		return err
	}
	return commit()
}

// ReadCurrent reads the active Codex connection settings from config.toml (lazily reading
// auth.json only when experimental_bearer_token is not present in config.toml).
func (w *CodexWriter) ReadCurrent() (*CurrentConfig, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(home, codexConfigFileName)
	raw, exists, err := ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", codexConfigFileName, err)
	}
	if !exists {
		return nil, &ui.UserError{
			Title: "未找到 Codex 配置文件",
			Cause: fmt.Sprintf("文件 %s 不存在。", configPath),
			Fix:   []string{"请先运行 agent-onboard 或 agent-onboard configure 完成配置。"},
		}
	}

	doc, err := ParseTOMLDoc(raw, codexConfigFileName)
	if err != nil {
		return nil, err
	}

	model, _ := doc["model"].(string)
	providerID, _ := doc["model_provider"].(string)
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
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
		cfg.APIKey = bearerToken
	} else {
		authRaw, authExists, err := ReadOptional(filepath.Join(home, codexAuthFileName))
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败：%w", codexAuthFileName, err)
		}
		if authExists {
			if err := CheckUTF16BOM(authRaw, codexAuthFileName); err != nil {
				return nil, err
			}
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

// MergeConfigTOML losslessly updates model, model_provider, [model_providers.custom],
// and active platform DefaultRules while preserving user comments, BOM, CRLF/LF, and unrelated tables.
func MergeConfigTOML(original []byte, opts WriteOptions) (string, error) {
	opts.BaseURL = strings.TrimSpace(opts.BaseURL)
	opts.APIKey = strings.TrimSpace(opts.APIKey)
	opts.Model = strings.TrimSpace(opts.Model)
	opts.TargetOS = strings.TrimSpace(opts.TargetOS)

	tomlOps := append(CodexCoreTOMLOps(opts), BuildDefaultTOMLOps(CodexDefaultRules, codexConfigFileName, opts.TargetOS)...)
	res, err := PatchTOML(original, codexConfigFileName, tomlOps, nil)
	if err != nil {
		return "", err
	}
	return string(res.Data), nil
}

// MergeAuthJSON updates only OPENAI_API_KEY inside ~/.codex/auth.json while preserving other keys.
func MergeAuthJSON(original []byte, apiKey string) ([]byte, error) {
	res, err := ApplyJSONPatch(
		original,
		codexAuthFileName,
		[]JSONPatchOp{
			{
				Path:   "OPENAI_API_KEY",
				Policy: PolicyOverwrite,
				Value:  strings.TrimSpace(apiKey),
			},
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return res.Data, nil
}

func resolvePrevCodexConfigRecord(backupDir string, existing *BackupManifest) *FileBackupRecord {
	var rec FileBackupRecord
	hasRec := false
	if existing != nil {
		if r, ok := existing.Files[codexConfigFileName]; ok {
			if existing.SchemaVersion >= ManifestSchemaV2 && len(r.ManagedEntries) > 0 {
				copyRec := r
				return &copyRec
			}
			rec = r
			hasRec = true
		}
	}

	backupPath := filepath.Join(backupDir, codexConfigFileName)
	_, backupErr := os.Lstat(backupPath)
	backupExistsOnDisk := backupErr == nil

	if !hasRec && !backupExistsOnDisk {
		return nil
	}

	origExisted := rec.OriginalExisted || backupExistsOnDisk
	var origDoc map[string]any
	if origExisted {
		if raw, err := os.ReadFile(backupPath); err == nil {
			origDoc, _ = ParseTOMLDoc(raw, codexConfigFileName+"（备份）")
		}
	}
	if origDoc == nil {
		origDoc = map[string]any{}
	}
	_, modelPre, _ := GetTOMLPath(origDoc, "model")
	_, providerPre, _ := GetTOMLPath(origDoc, "model_provider")
	_, customPre, _ := GetTOMLPath(origDoc, "model_providers."+CodexProviderID)

	return &FileBackupRecord{
		Private:         true,
		OriginalExisted: origExisted,
		ManagedSHA256:   rec.ManagedSHA256,
		ManagedEntries: []ManagedEntry{
			{Path: "model", Policy: PolicyOverwrite, PreExisted: modelPre},
			{Path: "model_provider", Policy: PolicyOverwrite, PreExisted: providerPre},
			{Path: "model_providers." + CodexProviderID, Policy: PolicyOverwrite, PreExisted: customPre, SectionCreated: !customPre},
		},
	}
}

func resolvePrevCodexAuthRecord(backupDir string, existing *BackupManifest) *FileBackupRecord {
	var rec FileBackupRecord
	hasRec := false
	if existing != nil {
		if r, ok := existing.Files[codexAuthFileName]; ok {
			if existing.SchemaVersion >= ManifestSchemaV2 && len(r.ManagedEntries) > 0 {
				copyRec := r
				return &copyRec
			}
			rec = r
			hasRec = true
		}
	}

	backupPath := filepath.Join(backupDir, codexAuthFileName)
	_, backupErr := os.Lstat(backupPath)
	backupExistsOnDisk := backupErr == nil

	if !hasRec && !backupExistsOnDisk {
		return nil
	}

	origExisted := rec.OriginalExisted || backupExistsOnDisk
	var keyPre bool
	if origExisted {
		if raw, err := os.ReadFile(backupPath); err == nil {
			if obj, err := ParseJSONObject(raw, codexAuthFileName+"（备份）"); err == nil {
				_, keyPre, _ = GetJSONPath(obj, "OPENAI_API_KEY")
			}
		}
	}
	return &FileBackupRecord{
		Private:         true,
		OriginalExisted: origExisted,
		ManagedSHA256:   rec.ManagedSHA256,
		ManagedEntries: []ManagedEntry{
			{
				Path:       "OPENAI_API_KEY",
				Policy:     PolicyOverwrite,
				PreExisted: keyPre,
			},
		},
	}
}

// rollbackFile is preserved for backward compatibility with internal package tests.
func rollbackFile(path string, original []byte, existed bool) {
	RollbackFile(path, original, existed, true)
}
