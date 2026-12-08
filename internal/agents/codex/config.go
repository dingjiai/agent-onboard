package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// userHomeDirFn is a package-level seam defaulting to os.UserHomeDir for isolated tests.
var userHomeDirFn = os.UserHomeDir

// Compile-time interface assertion.
var _ config.Writer = (*CodexWriter)(nil)

// CodexWriter manages ~/.codex/config.toml and ~/.codex/auth.json.
type CodexWriter struct {
	Home string
}

// CodexHome resolves the Codex config directory, honoring CODEX_HOME.
func CodexHome() (string, error) {
	if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
		return filepath.Clean(v), nil
	}
	home, err := userHomeDirFn()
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

func (w *CodexWriter) ClientID() string { return AgentID }

func (w *CodexWriter) BackupDir() string {
	home, err := w.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, config.BackupDirName)
}

func (w *CodexWriter) TargetPaths() []string {
	home, err := w.homeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, configFileName),
		filepath.Join(home, authFileName),
	}
}

// PreviewDefaults reports the safe out-of-box defaults that CodexWriter.Write will
// apply (or keep untouched if already set) for targetOS.
func (w *CodexWriter) PreviewDefaults(targetOS string) ([]config.DefaultPreview, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	var cachedDoc map[string]any
	docLoaded := false

	return config.PreviewDefaultRules(DefaultRules, targetOS, func(rule config.DefaultRule) (bool, error) {
		if !docLoaded {
			raw, exists, err := config.ReadOptional(filepath.Join(home, rule.FileKey))
			if err != nil {
				return false, fmt.Errorf("读取 %s 失败：%w", rule.FileKey, err)
			}
			if exists {
				cachedDoc, err = config.ParseTOMLDoc(raw, rule.FileKey)
				if err != nil {
					return false, err
				}
			} else {
				cachedDoc = map[string]any{}
			}
			docLoaded = true
		}
		_, found, err := config.GetTOMLPathSegments(cachedDoc, rule.Path)
		return found, err
	})
}

// Write backs up existing files on first touch, losslessly merges connection settings
// and active DefaultRules into config.toml and auth.json, and commits both files plus
// a scoped v2 manifest with owner-private permissions (0600 + non-fatal Windows NTFS DACL).
func (w *CodexWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	opts, err = config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}

	configPath := filepath.Join(home, configFileName)
	origConfig, configExisted, err := config.ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", configFileName, err)
	}

	authPath := filepath.Join(home, authFileName)
	origAuth, authExisted, err := config.ReadOptional(authPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", authFileName, err)
	}

	backupDir := filepath.Join(home, config.BackupDirName)
	existingManifest, err := config.ReadExistingManifest(backupDir, "")
	if err != nil {
		return nil, err
	}

	prevConfigRec := resolvePrevCodexConfigRecord(backupDir, existingManifest)
	prevAuthRec := resolvePrevCodexAuthRecord(backupDir, existingManifest)

	tomlOps := append(CoreTOMLOps(opts), config.BuildDefaultTOMLOps(DefaultRules, configFileName, opts.TargetOS)...)
	tomlRes, err := config.PatchTOML(origConfig, configFileName, tomlOps, prevConfigRec)
	if err != nil {
		return nil, err
	}

	authRes, err := config.ApplyJSONPatch(
		origAuth,
		authFileName,
		[]config.JSONPatchOp{
			{
				Path:   codexEnvKey,
				Policy: config.PolicyOverwrite,
				Value:  opts.APIKey,
			},
		},
		prevAuthRec,
	)
	if err != nil {
		return nil, err
	}

	txRes, err := config.CommitMultiFileTx(config.MultiFileTxRequest{
		ConfigHome:       home,
		BackupDir:        backupDir,
		ExistingManifest: existingManifest,
		Files: []config.StagedFileWrite{
			{
				BackupKey:      configFileName,
				TargetPath:     configPath,
				Scope:          config.ScopeConfigHome,
				Private:        true,
				OrigData:       origConfig,
				OrigExisted:    configExisted,
				NewData:        tomlRes.Data,
				ManagedEntries: tomlRes.ManagedEntries,
				KeepInManifest: true,
			},
			{
				BackupKey:      authFileName,
				TargetPath:     authPath,
				Scope:          config.ScopeConfigHome,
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

func (w *CodexWriter) restoreRequest(opts config.RestoreOptions) (config.MultiFileRestoreRequest, error) {
	home, err := w.homeDir()
	if err != nil {
		return config.MultiFileRestoreRequest{}, err
	}
	return config.MultiFileRestoreRequest{
		ClientDisplayName: "Codex",
		ConfigHome:        home,
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Force:             opts.Force,
		FormatForKey: func(backupKey string) config.FileFormat {
			if strings.EqualFold(filepath.Ext(backupKey), ".json") {
				return config.FormatJSON
			}
			return config.FormatTOML
		},
		DefaultPrivate: func(_ string) bool {
			return true
		},
	}, nil
}

// PlanStagedRestore performs Phase 1 validation and returns a StagedRestorePlan
// for cross-agent atomic Phase-2 rollback (A-NEW-2).
func (w *CodexWriter) PlanStagedRestore(opts config.RestoreOptions) (*config.StagedRestorePlan, error) {
	req, err := w.restoreRequest(opts)
	if err != nil {
		return nil, err
	}
	return config.PlanMultiFileStagedRestore(req)
}

// PlanRestore performs Phase 1 (read-only manifest validation, tamper checking, and
// surgical restore planning) for config.toml and auth.json without mutating disk.
func (w *CodexWriter) PlanRestore(opts config.RestoreOptions) (func() error, error) {
	req, err := w.restoreRequest(opts)
	if err != nil {
		return nil, err
	}
	return config.PlanMultiFileRestore(req)
}

// Restore reverts config.toml and auth.json using a two-phase plan/execute flow.
func (w *CodexWriter) Restore(opts config.RestoreOptions) error {
	commit, err := w.PlanRestore(opts)
	if err != nil {
		return err
	}
	return commit()
}

// ReadCurrent reads the active Codex connection settings from config.toml (lazily reading
// auth.json only when experimental_bearer_token is not present in config.toml).
func (w *CodexWriter) ReadCurrent() (*config.CurrentConfig, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(home, configFileName)
	raw, exists, err := config.ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", configFileName, err)
	}
	if !exists {
		return nil, &ui.UserError{
			Title: "未找到 Codex 配置文件",
			Cause: fmt.Sprintf("文件 %s 不存在。", configPath),
			Fix:   []string{"请先运行 agent-onboard 或 agent-onboard configure 完成配置。"},
		}
	}

	doc, err := config.ParseTOMLDoc(raw, configFileName)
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

	cfg := &config.CurrentConfig{
		Model:   strings.TrimSpace(model),
		BaseURL: baseURL,
	}
	if bearerToken != "" {
		cfg.APIKey = bearerToken
	} else {
		authRaw, authExists, err := config.ReadOptional(filepath.Join(home, authFileName))
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败：%w", authFileName, err)
		}
		if authExists {
			if err := config.CheckUTF16BOM(authRaw, authFileName); err != nil {
				return nil, err
			}
			var authMap map[string]any
			if err := json.Unmarshal(config.StripUTF8BOM(authRaw), &authMap); err == nil {
				if v, ok := authMap[codexEnvKey].(string); ok {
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
func MergeConfigTOML(original []byte, opts config.WriteOptions) (string, error) {
	opts.BaseURL = strings.TrimSpace(opts.BaseURL)
	opts.APIKey = strings.TrimSpace(opts.APIKey)
	opts.Model = strings.TrimSpace(opts.Model)
	opts.TargetOS = strings.TrimSpace(opts.TargetOS)

	tomlOps := append(CoreTOMLOps(opts), config.BuildDefaultTOMLOps(DefaultRules, configFileName, opts.TargetOS)...)
	res, err := config.PatchTOML(original, configFileName, tomlOps, nil)
	if err != nil {
		return "", err
	}
	return string(res.Data), nil
}

// MergeAuthJSON updates only OPENAI_API_KEY inside ~/.codex/auth.json while preserving other keys.
func MergeAuthJSON(original []byte, apiKey string) ([]byte, error) {
	res, err := config.ApplyJSONPatch(
		original,
		authFileName,
		[]config.JSONPatchOp{
			{
				Path:   codexEnvKey,
				Policy: config.PolicyOverwrite,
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

func resolvePrevCodexConfigRecord(backupDir string, existing *config.BackupManifest) *config.FileBackupRecord {
	var rec config.FileBackupRecord
	hasRec := false
	if existing != nil {
		if r, ok := existing.Files[configFileName]; ok {
			if existing.SchemaVersion >= config.ManifestSchemaV2 && len(r.ManagedEntries) > 0 {
				copyRec := r
				return &copyRec
			}
			rec = r
			hasRec = true
		}
	}

	backupPath := filepath.Join(backupDir, configFileName)
	_, backupErr := os.Lstat(backupPath)
	backupExistsOnDisk := backupErr == nil
	inCrashRecovery := existing == nil && config.HasPreCrashBackupDir(backupDir)

	if !hasRec && !backupExistsOnDisk && !inCrashRecovery {
		return nil
	}

	origExisted := rec.OriginalExisted || backupExistsOnDisk
	var origDoc map[string]any
	if origExisted {
		if raw, err := os.ReadFile(backupPath); err == nil {
			origDoc, _ = config.ParseTOMLDoc(raw, configFileName+"（备份）")
		}
	}
	if origDoc == nil {
		origDoc = map[string]any{}
	}
	_, modelPre, _ := config.GetTOMLPath(origDoc, "model")
	_, providerPre, _ := config.GetTOMLPath(origDoc, "model_provider")
	_, customPre, _ := config.GetTOMLPath(origDoc, "model_providers."+CodexProviderID)

	entries := []config.ManagedEntry{
		{Path: "model", Policy: config.PolicyOverwrite, PreExisted: modelPre},
		{Path: "model_provider", Policy: config.PolicyOverwrite, PreExisted: providerPre},
		{Path: "model_providers." + CodexProviderID, Policy: config.PolicyOverwrite, PreExisted: customPre, SectionCreated: !customPre},
	}
	for _, rule := range DefaultRules {
		if rule.FileKey != configFileName || len(rule.Path) == 0 {
			continue
		}
		if _, rulePre, _ := config.GetTOMLPathSegments(origDoc, rule.Path); !rulePre {
			secCreated := false
			if len(rule.Path) > 1 {
				_, parentPre, _ := config.GetTOMLPathSegments(origDoc, rule.Path[:len(rule.Path)-1])
				secCreated = !parentPre
			}
			writtenSHA, _ := config.CanonicalJSONSHA256(rule.DotPath(), rule.Value)
			entries = append(entries, config.ManagedEntry{
				Path:           rule.DotPath(),
				Policy:         config.PolicySetIfAbsent,
				PreExisted:     false,
				SectionCreated: secCreated,
				WrittenSHA256:  writtenSHA,
			})
		}
	}

	return &config.FileBackupRecord{
		Private:         true,
		OriginalExisted: origExisted,
		ManagedSHA256:   rec.ManagedSHA256,
		ManagedEntries:  entries,
	}
}

func resolvePrevCodexAuthRecord(backupDir string, existing *config.BackupManifest) *config.FileBackupRecord {
	var rec config.FileBackupRecord
	hasRec := false
	if existing != nil {
		if r, ok := existing.Files[authFileName]; ok {
			if existing.SchemaVersion >= config.ManifestSchemaV2 && len(r.ManagedEntries) > 0 {
				copyRec := r
				return &copyRec
			}
			rec = r
			hasRec = true
		}
	}

	backupPath := filepath.Join(backupDir, authFileName)
	_, backupErr := os.Lstat(backupPath)
	backupExistsOnDisk := backupErr == nil
	inCrashRecovery := existing == nil && config.HasPreCrashBackupDir(backupDir)

	if !hasRec && !backupExistsOnDisk && !inCrashRecovery {
		return nil
	}

	origExisted := rec.OriginalExisted || backupExistsOnDisk
	var keyPre bool
	if origExisted {
		if raw, err := os.ReadFile(backupPath); err == nil {
			if obj, err := config.ParseJSONObject(raw, authFileName+"（备份）"); err == nil {
				_, keyPre, _ = config.GetJSONPath(obj, codexEnvKey)
			}
		}
	}
	return &config.FileBackupRecord{
		Private:         true,
		OriginalExisted: origExisted,
		ManagedSHA256:   rec.ManagedSHA256,
		ManagedEntries: []config.ManagedEntry{
			{
				Path:       codexEnvKey,
				Policy:     config.PolicyOverwrite,
				PreExisted: keyPre,
			},
		},
	}
}
