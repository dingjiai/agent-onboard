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
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// writePrivateFileWithReport is a package seam defaulting to state.AtomicWritePrivateFileWithReport.
var writePrivateFileWithReport = state.AtomicWritePrivateFileWithReport

func stripUTF8BOM(b []byte) []byte {
	return bytes.TrimPrefix(b, utf8BOM)
}

const (
	CodexProviderID = "custom"
	backupDirName   = "backup-agent-onboard"
	manifestFile    = "manifest.json"
)

// CodexWriter manages ~/.codex/config.toml (and optionally ~/.codex/auth.json).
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
	return filepath.Join(w.Home, backupDirName)
}

func (w *CodexWriter) TargetPaths() []string {
	return []string{
		filepath.Join(w.Home, "config.toml"),
		filepath.Join(w.Home, "auth.json"),
	}
}

type fileBackupRecord struct {
	OriginalExisted bool   `json:"original_existed"`
	ManagedSHA256   string `json:"managed_sha256"`
}

type backupManifest struct {
	SchemaVersion int                         `json:"schema_version"`
	Files         map[string]fileBackupRecord `json:"files"`
}

// Write backs up existing files on first touch, merges only the connection
// elements into config.toml and auth.json (the sole official Codex auth_json format),
// and atomically writes the results with SHA-256 tamper records.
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
	origConfig, configExisted, err := readOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf("读取 config.toml 失败：%w", err)
	}

	updatedTOML, err := MergeConfigTOML(origConfig, opts)
	if err != nil {
		return nil, err
	}

	authPath := filepath.Join(w.Home, "auth.json")
	origAuth, authExisted, err := readOptional(authPath)
	if err != nil {
		return nil, fmt.Errorf("读取 auth.json 失败：%w", err)
	}
	updatedAuth, err := MergeAuthJSON(origAuth, opts.APIKey)
	if err != nil {
		return nil, err
	}
	writtenPaths := []string{configPath, authPath}

	backupDir := w.BackupDir()
	existingManifest, _ := readManifest(backupDir)

	var warnings []string
	if warn, err := ensureFileBackup(backupDir, existingManifest, "config.toml", origConfig, configExisted); err != nil {
		return nil, err
	} else if warn != "" {
		warnings = appendUniqueWarning(warnings, warn)
	}
	if warn, err := ensureFileBackup(backupDir, existingManifest, "auth.json", origAuth, authExisted); err != nil {
		return nil, err
	} else if warn != "" {
		warnings = appendUniqueWarning(warnings, warn)
	}

	if err := state.AtomicWriteFile(configPath, []byte(updatedTOML), 0o600); err != nil {
		return nil, fmt.Errorf("写入 config.toml 失败：%w", err)
	}
	if _, warn, err := writePrivateFileWithReport(authPath, updatedAuth, 0o600); err != nil {
		rollbackFile(configPath, origConfig, configExisted)
		return nil, fmt.Errorf("写入 auth.json 失败：%w", err)
	} else if warn != "" {
		warnings = appendUniqueWarning(warnings, warn)
	}

	m := backupManifest{
		SchemaVersion: 1,
		Files:         map[string]fileBackupRecord{},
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
	m.Files["config.toml"] = fileBackupRecord{
		OriginalExisted: origCfgFlag,
		ManagedSHA256:   sha256Hex([]byte(updatedTOML)),
	}
	origAuthFlag := authExisted
	if existingManifest != nil {
		if prev, ok := existingManifest.Files["auth.json"]; ok {
			origAuthFlag = prev.OriginalExisted
		}
	}
	m.Files["auth.json"] = fileBackupRecord{
		OriginalExisted: origAuthFlag,
		ManagedSHA256:   sha256Hex(updatedAuth),
	}

	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("生成备份清单失败：%w", err)
	}
	if err := state.AtomicWriteFile(filepath.Join(backupDir, manifestFile), append(mb, '\n'), 0o600); err != nil {
		rollbackFile(configPath, origConfig, configExisted)
		rollbackFile(authPath, origAuth, authExisted)
		return nil, fmt.Errorf("写入恢复清单失败：%w", err)
	}

	return &WriteResult{
		WrittenPaths: writtenPaths,
		BackupDir:    backupDir,
		Warnings:     warnings,
	}, nil
}

// Restore reverts config.toml (and auth.json if managed) back to the pre-onboarding snapshot.
func (w *CodexWriter) Restore(opts RestoreOptions) error {
	backupDir := w.BackupDir()
	m, err := readManifest(backupDir)
	if err != nil {
		return &ui.UserError{
			Title: "未找到可还原的 Codex 配置备份",
			Cause: fmt.Sprintf("目录 %s 中不存在有效的恢复清单。", backupDir),
			Fix:   []string{"如果你此前未通过 agent-onboard 写入过配置，无需还原。"},
			Err:   err,
		}
	}

	// Pre-check all managed files for manual edits before mutating anything.
	if !opts.Force {
		for name, rec := range m.Files {
			targetPath := filepath.Join(w.Home, name)
			current, exists, err := readOptional(targetPath)
			if err != nil {
				return fmt.Errorf("检查 %s 失败：%w", name, err)
			}
			if exists && rec.ManagedSHA256 != "" && sha256Hex(current) != rec.ManagedSHA256 {
				return &ui.UserError{
					Title: fmt.Sprintf("检测到 %s 已被手动修改，已停止还原", name),
					Cause: "当前文件内容与 agent-onboard 写入时的校验值不一致，为避免覆盖你的手工改动已中止操作。",
					Fix: []string{
						"如需保留手动修改，无需继续操作。",
						"如确定要强制覆盖还原，请附加 --force 参数重试。",
					},
				}
			}
		}
	}

	for name, rec := range m.Files {
		targetPath := filepath.Join(w.Home, name)
		if rec.OriginalExisted {
			backupData, err := os.ReadFile(filepath.Join(backupDir, name))
			if err != nil {
				return fmt.Errorf("读取备份文件 %s 失败：%w", name, err)
			}
			if isPrivateConfigFile(name) {
				if _, _, err := writePrivateFileWithReport(targetPath, backupData, 0o600); err != nil {
					return fmt.Errorf("还原 %s 失败：%w", name, err)
				}
			} else {
				if err := state.AtomicWriteFile(targetPath, backupData, 0o600); err != nil {
					return fmt.Errorf("还原 %s 失败：%w", name, err)
				}
			}
		} else {
			if err := os.Remove(targetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("清理新建文件 %s 失败：%w", name, err)
			}
		}
	}

	_ = os.RemoveAll(backupDir)
	return nil
}

// ReadCurrent reads the active Codex connection settings from config.toml (and auth.json).
func (w *CodexWriter) ReadCurrent() (*CurrentConfig, error) {
	configPath := filepath.Join(w.Home, "config.toml")
	raw, exists, err := readOptional(configPath)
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

	parsed := parseCodexTOML(string(stripUTF8BOM(raw)))
	providerID := parsed.modelProvider
	if providerID == "" {
		providerID = CodexProviderID
	}
	sec := parsed.providers[providerID]

	cfg := &CurrentConfig{
		Model:   parsed.model,
		BaseURL: sec.baseURL,
	}
	if sec.bearerToken != "" {
		// Backward-compatible read if the user manually configured experimental_bearer_token.
		cfg.APIKey = sec.bearerToken
	} else {
		authRaw, authExists, err := readOptional(filepath.Join(w.Home, "auth.json"))
		if err != nil {
			return nil, fmt.Errorf("读取 auth.json 失败：%w", err)
		}
		if authExists {
			var authMap map[string]any
			if err := json.Unmarshal(stripUTF8BOM(authRaw), &authMap); err == nil {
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
// while preserving all user comments and unrelated settings.
func MergeConfigTOML(original []byte, opts WriteOptions) (string, error) {
	normalized := strings.ReplaceAll(string(stripUTF8BOM(original)), "\r\n", "\n")
	var lines []string
	if strings.TrimSpace(normalized) != "" {
		lines = strings.Split(normalized, "\n")
	}

	var root, rest []string
	section := ""
	seenSection := false

	for _, line := range lines {
		trim := strings.TrimSpace(line)
		header := strings.TrimSpace(strings.SplitN(trim, "#", 2)[0])
		if strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]") {
			section = normalizeSection(header)
			if isManagedSection(section) {
				continue
			}
			seenSection = true
			rest = append(rest, line)
			continue
		}
		if isManagedSection(section) {
			continue
		}
		if section == "" {
			keyName, _, hasEquals := strings.Cut(trim, "=")
			keyName = strings.TrimSpace(keyName)
			if hasEquals && (keyName == "model" || keyName == "model_provider") {
				if strings.Contains(line, `"""`) || strings.Contains(line, "'''") {
					return "", &ui.UserError{
						Title: "检测到复杂多行 TOML 配置，已停止自动修改",
						Cause: "现有 config.toml 中的 model / model_provider 使用了多行字符串格式，为避免破坏原文件已拒绝猜测修改。",
						Fix:   []string{"请先手动清理 config.toml 中的多行 model / model_provider 定义后重试。"},
					}
				}
				continue
			}
		}
		if seenSection {
			rest = append(rest, line)
		} else {
			root = append(root, line)
		}
	}

	// Trim trailing blank lines from root to avoid accumulating empty lines on repeated runs.
	for len(root) > 0 && strings.TrimSpace(root[len(root)-1]) == "" {
		root = root[:len(root)-1]
	}

	block := []string{
		fmt.Sprintf("model = %q", opts.Model),
		fmt.Sprintf("model_provider = %q", CodexProviderID),
		"",
		"[model_providers." + CodexProviderID + "]",
		fmt.Sprintf("name = %q", CodexProviderID),
		fmt.Sprintf("base_url = %q", opts.BaseURL),
		`wire_api = "responses"`,
		"requires_openai_auth = true",
	}

	out := append([]string{}, root...)
	if len(out) > 0 {
		out = append(out, "")
	}
	out = append(out, block...)
	if len(rest) > 0 {
		// Trim leading blank lines in rest.
		for len(rest) > 0 && strings.TrimSpace(rest[0]) == "" {
			rest = rest[1:]
		}
		if len(rest) > 0 {
			out = append(out, "")
			out = append(out, rest...)
		}
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n", nil
}

// MergeAuthJSON updates only OPENAI_API_KEY inside ~/.codex/auth.json while preserving other keys.
func MergeAuthJSON(original []byte, apiKey string) ([]byte, error) {
	cleaned := stripUTF8BOM(original)
	obj := map[string]any{}
	if len(strings.TrimSpace(string(cleaned))) > 0 {
		if err := json.Unmarshal(cleaned, &obj); err != nil {
			return nil, &ui.UserError{
				Title: "现有 auth.json 格式损坏，无法安全合并",
				Cause: fmt.Sprintf("解析 auth.json 失败：%v", err),
				Fix:   []string{"请检查或备份后移走现有的 ~/.codex/auth.json 文件，再重试。"},
				Err:   err,
			}
		}
	}
	obj["OPENAI_API_KEY"] = apiKey
	data, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func normalizeSection(header string) string {
	if strings.HasPrefix(header, "[[") && strings.HasSuffix(header, "]]") {
		return "[[" + strings.TrimSpace(header[2:len(header)-2]) + "]]"
	}
	return "[" + strings.TrimSpace(header[1:len(header)-1]) + "]"
}

func isManagedSection(section string) bool {
	name := strings.Trim(section, "[]")
	return name == "model_providers."+CodexProviderID || strings.HasPrefix(name, "model_providers."+CodexProviderID+".")
}

type parsedProvider struct {
	baseURL     string
	bearerToken string
}

type parsedCodex struct {
	model         string
	modelProvider string
	providers     map[string]parsedProvider
}

func parseCodexTOML(content string) parsedCodex {
	content = strings.TrimPrefix(content, "\uFEFF")
	res := parsedCodex{providers: map[string]parsedProvider{}}
	section := ""
	for _, rawLine := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		header := strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
		if strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]") {
			section = strings.Trim(normalizeSection(header), "[]")
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = parseTOMLValue(v)
		if section == "" {
			switch k {
			case "model":
				res.model = v
			case "model_provider":
				res.modelProvider = v
			}
		} else if strings.HasPrefix(section, "model_providers.") {
			id := strings.TrimPrefix(section, "model_providers.")
			p := res.providers[id]
			switch k {
			case "base_url":
				p.baseURL = v
			case "experimental_bearer_token":
				p.bearerToken = v
			}
			res.providers[id] = p
		}
	}
	return res
}

func parseTOMLValue(raw string) string {
	val := strings.TrimSpace(raw)
	if len(val) >= 2 && val[0] == '"' {
		// Find closing unescaped quote.
		escaped := false
		for i := 1; i < len(val); i++ {
			if escaped {
				escaped = false
				continue
			}
			if val[i] == '\\' {
				escaped = true
				continue
			}
			if val[i] == '"' {
				var unquoted string
				if err := json.Unmarshal([]byte(val[:i+1]), &unquoted); err == nil {
					return unquoted
				}
				return val[1:i]
			}
		}
	}
	if len(val) >= 2 && val[0] == '\'' {
		if end := strings.IndexByte(val[1:], '\''); end >= 0 {
			return val[1 : 1+end]
		}
	}
	return strings.TrimSpace(strings.SplitN(val, "#", 2)[0])
}

func readOptional(path string) ([]byte, bool, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		return b, true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, err
}

func readManifest(backupDir string) (*backupManifest, error) {
	data, err := os.ReadFile(filepath.Join(backupDir, manifestFile))
	if err != nil {
		return nil, err
	}
	var m backupManifest
	if err := json.Unmarshal(stripUTF8BOM(data), &m); err != nil {
		return nil, err
	}
	if m.Files == nil {
		m.Files = map[string]fileBackupRecord{}
	}
	return &m, nil
}

func ensureFileBackup(backupDir string, existing *backupManifest, name string, original []byte, existed bool) (string, error) {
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
		if isPrivateConfigFile(name) {
			_, warn, err := writePrivateFileWithReport(target, original, 0o600)
			if err != nil {
				return "", fmt.Errorf("备份 %s 失败：%w", name, err)
			}
			return warn, nil
		}
		if err := state.AtomicWriteFile(target, original, 0o600); err != nil {
			return "", fmt.Errorf("备份 %s 失败：%w", name, err)
		}
	}
	return "", nil
}

func rollbackFile(path string, original []byte, existed bool) {
	if existed {
		if isPrivateConfigFile(path) {
			_, _, _ = writePrivateFileWithReport(path, original, 0o600)
		} else {
			_ = state.AtomicWriteFile(path, original, 0o600)
		}
	} else {
		_ = os.Remove(path)
	}
}

func isPrivateConfigFile(name string) bool {
	return strings.EqualFold(filepath.Base(name), "auth.json")
}

func appendUniqueWarning(list []string, warn string) []string {
	for _, existing := range list {
		if existing == warn {
			return list
		}
	}
	return append(list, warn)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
