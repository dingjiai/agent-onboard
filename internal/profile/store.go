package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const (
	profilesDirName     = "profiles"
	maxProfileFileBytes = 4 << 20
)

// SavedProfile stores a user's third-party API key profile privately under
// <AppHome>/profiles/<canonical_agent_id>.json (0700 dir / 0600 file).
type SavedProfile struct {
	AgentID           string          `json:"agent_id"`
	BaseURL           string          `json:"base_url"`
	APIKey            string          `json:"api_key"`
	Model             string          `json:"model,omitempty"`
	OpusModel         string          `json:"opus_model,omitempty"`
	SonnetModel       string          `json:"sonnet_model,omitempty"`
	HaikuModel        string          `json:"haiku_model,omitempty"`
	AuthMode          config.AuthMode `json:"auth_mode,omitempty"`
	AllowInsecureHTTP bool            `json:"allow_insecure_http,omitempty"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

// Summary is a strictly secret-free projection of SavedProfile safe for /api/inspect.
// It NEVER contains plaintext or masked API keys.
type Summary struct {
	HasKey            bool            `json:"has_key"`
	BaseURL           string          `json:"base_url,omitempty"`
	Model             string          `json:"model,omitempty"`
	OpusModel         string          `json:"opus_model,omitempty"`
	SonnetModel       string          `json:"sonnet_model,omitempty"`
	HaikuModel        string          `json:"haiku_model,omitempty"`
	AuthMode          config.AuthMode `json:"auth_mode,omitempty"`
	AllowInsecureHTTP bool            `json:"allow_insecure_http,omitempty"`
	UpdatedAt         string          `json:"updated_at,omitempty"`
}

// AuthScopeForTarget normalizes any target ID, alias, or auth scope into the canonical
// profile vault scope (e.g. codex-cli / codex-app / codex -> codex; claude-cli / claude -> claude-cli).
func AuthScopeForTarget(id string) string {
	norm := strings.ToLower(strings.TrimSpace(id))
	if norm == "" {
		return ""
	}
	if recipe, ok := catalog.GetTargetRecipe(norm); ok && strings.TrimSpace(recipe.AuthScope) != "" {
		return strings.ToLower(strings.TrimSpace(recipe.AuthScope))
	}
	return norm
}

// CanonicalAgentID is a thin alias for AuthScopeForTarget retained for call-site clarity.
func CanonicalAgentID(agentID string) string {
	return AuthScopeForTarget(agentID)
}

func validateCanonicalID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\:`) || filepath.Base(id) != id {
		return fmt.Errorf(i18n.T("非法的配置档案标识：%q", "invalid profile agent ID: %q"), id)
	}
	return nil
}

// Dir returns the vault directory <AppHome>/profiles.
func Dir(appHome string) string {
	h := strings.TrimSpace(appHome)
	if h == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(h), profilesDirName)
}

// Path returns the vault file path <AppHome>/profiles/<canonical_id>.json.
func Path(appHome, agentID string) (string, error) {
	home := strings.TrimSpace(appHome)
	dir := Dir(home)
	if dir == "" {
		return "", errors.New(i18n.T("应用数据目录未指定", "app home directory is not specified"))
	}
	id := CanonicalAgentID(agentID)
	if err := validateCanonicalID(id); err != nil {
		return "", err
	}
	target := filepath.Join(dir, id+".json")
	if _, err := fsutil.EnsureStrictDescendant(filepath.Clean(home), target); err != nil {
		return "", err
	}
	if _, err := fsutil.EnsureStrictDescendant(dir, target); err != nil {
		return "", err
	}
	return target, nil
}

func checkProfileDir(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeType != os.ModeDir {
		return true, fmt.Errorf(i18n.T("密钥保险箱目录异常（拒绝符号链接或非目录）：%s", "unsafe profiles vault directory (symlink or non-directory rejected): %s"), dir)
	}
	return true, nil
}

func checkProfileFile(target string) (os.FileInfo, error) {
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf(i18n.T("密钥保险箱文件异常（拒绝符号链接或非常规文件）：%s", "unsafe profile file (symlink or non-regular file rejected): %s"), target)
	}
	return info, nil
}

// Save atomically persists a SavedProfile under <AppHome>/profiles/<id>.json with 0700/0600 permissions.
func Save(appHome string, p SavedProfile) error {
	id := CanonicalAgentID(p.AgentID)
	target, err := Path(appHome, id)
	if err != nil {
		return err
	}
	p.AgentID = id
	p.BaseURL = strings.TrimSpace(p.BaseURL)
	p.APIKey = strings.TrimSpace(p.APIKey)
	p.Model = strings.TrimSpace(p.Model)
	p.OpusModel = strings.TrimSpace(p.OpusModel)
	p.SonnetModel = strings.TrimSpace(p.SonnetModel)
	p.HaikuModel = strings.TrimSpace(p.HaikuModel)
	p.AuthMode = config.AuthMode(strings.ToLower(strings.TrimSpace(string(p.AuthMode))))
	if p.BaseURL == "" || p.APIKey == "" {
		return errors.New(i18n.T("保存密钥保险箱失败：BaseURL 和 APIKey 均不能为空", "cannot save profile: BaseURL and APIKey must both be non-empty"))
	}
	if strings.HasPrefix(strings.ToLower(p.BaseURL), "http://") {
		p.AllowInsecureHTTP = true
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = time.Now().UTC()
	} else {
		p.UpdatedAt = p.UpdatedAt.UTC()
	}

	dir := filepath.Dir(target)
	dirExists, err := checkProfileDir(dir)
	if err != nil {
		return err
	}
	if !dirExists {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf(i18n.T("创建密钥保险箱目录失败：%w", "failed to create profiles vault directory: %w"), err)
		}
		if _, err := checkProfileDir(dir); err != nil {
			return err
		}
	}
	_ = os.Chmod(dir, 0o700)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(p); err != nil {
		return fmt.Errorf(i18n.T("序列化密钥保险箱失败：%w", "failed to encode profile: %w"), err)
	}
	if err := fsutil.AtomicWriteFileNoFollow(target, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf(i18n.T("写入密钥保险箱失败：%w", "failed to write profile: %w"), err)
	}
	return nil
}

// Load reads the SavedProfile for agentID. Missing files return (nil, nil).
func Load(appHome, agentID string) (*SavedProfile, error) {
	target, err := Path(appHome, agentID)
	if err != nil {
		return nil, err
	}
	dirExists, err := checkProfileDir(filepath.Dir(target))
	if err != nil {
		return nil, err
	}
	if !dirExists {
		return nil, nil
	}
	info, err := checkProfileFile(target)
	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, nil
	}
	if info.Size() > maxProfileFileBytes {
		return nil, fmt.Errorf(i18n.T("密钥保险箱文件超过大小上限（%d 字节）：%s", "profile file exceeds size limit (%d bytes): %s"), maxProfileFileBytes, target)
	}
	f, err := os.Open(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxProfileFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxProfileFileBytes {
		return nil, fmt.Errorf(i18n.T("密钥保险箱文件超过大小上限（%d 字节）：%s", "profile file exceeds size limit (%d bytes): %s"), maxProfileFileBytes, target)
	}
	var p SavedProfile
	if err := json.Unmarshal(bytes.TrimSpace(config.StripUTF8BOM(raw)), &p); err != nil {
		return nil, fmt.Errorf(i18n.T("解析密钥保险箱失败：%w", "failed to parse saved profile: %w"), err)
	}
	p.AgentID = CanonicalAgentID(p.AgentID)
	if p.AgentID == "" {
		p.AgentID = CanonicalAgentID(agentID)
	}
	p.BaseURL = strings.TrimSpace(p.BaseURL)
	p.APIKey = strings.TrimSpace(p.APIKey)
	p.Model = strings.TrimSpace(p.Model)
	p.OpusModel = strings.TrimSpace(p.OpusModel)
	p.SonnetModel = strings.TrimSpace(p.SonnetModel)
	p.HaikuModel = strings.TrimSpace(p.HaikuModel)
	p.AuthMode = config.AuthMode(strings.ToLower(strings.TrimSpace(string(p.AuthMode))))
	if p.BaseURL == "" || p.APIKey == "" {
		return nil, nil
	}
	if strings.HasPrefix(strings.ToLower(p.BaseURL), "http://") {
		p.AllowInsecureHTTP = true
	}
	return &p, nil
}

// LoadSummary returns a read-only, secret-free Summary for agentID.
// Missing or incomplete profiles return (nil, nil).
func LoadSummary(appHome, agentID string) (*Summary, error) {
	p, err := Load(appHome, agentID)
	if err != nil || p == nil {
		return nil, err
	}
	sum := &Summary{
		HasKey:            p.APIKey != "",
		BaseURL:           p.BaseURL,
		Model:             p.Model,
		OpusModel:         p.OpusModel,
		SonnetModel:       p.SonnetModel,
		HaikuModel:        p.HaikuModel,
		AuthMode:          p.AuthMode,
		AllowInsecureHTTP: p.AllowInsecureHTTP,
	}
	if !p.UpdatedAt.IsZero() {
		sum.UpdatedAt = p.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return sum, nil
}
