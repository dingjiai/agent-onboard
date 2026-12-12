package gemini

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

var userHomeDirFn = os.UserHomeDir

var (
	_ config.Writer                    = (*GeminiWriter)(nil)
	_ config.AuthInspector             = (*GeminiWriter)(nil)
	_ config.OfficialLoginPreparer     = (*GeminiWriter)(nil)
	_ config.OfficialLoginPathProvider = (*GeminiWriter)(nil)
	_ config.OAuthSessionCleaner       = (*GeminiWriter)(nil)
	_ config.LiveProfileReader         = (*GeminiWriter)(nil)
)

var managedEnvKeys = map[string]bool{
	"GEMINI_API_KEY":                true,
	"GOOGLE_GEMINI_BASE_URL":        true,
	"GEMINI_MODEL":                  true,
	"GEMINI_API_KEY_AUTH_MECHANISM": true,
}

// GeminiConfigDir resolves the Gemini CLI config directory (~/.gemini).
func GeminiConfigDir() (string, error) {
	home, err := userHomeDirFn()
	if err != nil {
		return "", fmt.Errorf(i18n.T("无法确定用户主目录：%w", "failed to resolve user home directory: %w"), err)
	}
	return filepath.Join(home, ".gemini"), nil
}

// GeminiWriter manages ~/.gemini/settings.json and ~/.gemini/.env losslessly.
type GeminiWriter struct {
	Home      string
	LookupEnv func(name string) string
}

// NewGeminiWriter constructs a GeminiWriter targeting home.
func NewGeminiWriter(home string) *GeminiWriter {
	trimmed := strings.TrimSpace(home)
	if trimmed != "" {
		trimmed = filepath.Clean(trimmed)
	}
	return &GeminiWriter{Home: trimmed, LookupEnv: os.Getenv}
}

func (w *GeminiWriter) lookupEnv(name string) string {
	fn := w.LookupEnv
	if fn == nil {
		fn = os.Getenv
	}
	return strings.TrimSpace(fn(strings.TrimSpace(name)))
}

func (w *GeminiWriter) homeDir() (string, error) {
	if w == nil || strings.TrimSpace(w.Home) == "" {
		return "", errors.New(i18n.T("Gemini CLI 配置目录未指定", "Gemini CLI config directory is not set"))
	}
	return filepath.Clean(strings.TrimSpace(w.Home)), nil
}

func (w *GeminiWriter) ClientID() string  { return AgentID }
func (w *GeminiWriter) BackupDir() string { return filepath.Join(w.Home, config.BackupDirName) }
func (w *GeminiWriter) TargetPaths() []string {
	return []string{filepath.Join(w.Home, settingsFileName), filepath.Join(w.Home, envFileName)}
}
func (w *GeminiWriter) OfficialLoginPaths() []string {
	return []string{
		filepath.Join(w.Home, settingsFileName),
		filepath.Join(w.Home, envFileName),
		filepath.Join(w.Home, oauthCredsFileName),
		filepath.Join(w.Home, accountsFileName),
	}
}
func (w *GeminiWriter) PreviewDefaults(_ string) ([]config.DefaultPreview, error) { return nil, nil }

func (w *GeminiWriter) readSettings(path string) (map[string]any, bool, error) {
	raw, existed, err := config.ReadOptional(path)
	if err != nil {
		return nil, false, err
	}
	if !existed || len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, existed, nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, true, fmt.Errorf(i18n.T("解析 %s 失败：%w", "failed to parse %s: %w"), path, err)
	}
	if root == nil {
		root = map[string]any{}
	}
	return root, true, nil
}

func ensureMap(parent map[string]any, key string) map[string]any {
	if m, ok := parent[key].(map[string]any); ok && m != nil {
		return m
	}
	m := map[string]any{}
	parent[key] = m
	return m
}

func nestedString(root map[string]any, keys ...string) string {
	cur := root
	for i, k := range keys {
		v, ok := cur[k]
		if !ok {
			return ""
		}
		if i == len(keys)-1 {
			if s, ok := v.(string); ok {
				return strings.TrimSpace(s)
			}
			return ""
		}
		next, ok := v.(map[string]any)
		if !ok || next == nil {
			return ""
		}
		cur = next
	}
	return ""
}

type envLine struct {
	raw string
	key string
	val string
}

func parseDotEnv(raw []byte) ([]envLine, map[string]string) {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.TrimPrefix(text, "\uFEFF")
	if text == "" {
		return nil, map[string]string{}
	}
	rawLines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	lines := make([]envLine, 0, len(rawLines))
	vals := make(map[string]string)
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			lines = append(lines, envLine{raw: line})
			continue
		}
		body := trimmed
		if strings.HasPrefix(body, "export ") {
			body = strings.TrimSpace(strings.TrimPrefix(body, "export "))
		}
		k, v, ok := strings.Cut(body, "=")
		if !ok {
			lines = append(lines, envLine{raw: line})
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			lines = append(lines, envLine{raw: line})
			continue
		}
		val := unquoteEnvValue(strings.TrimSpace(v))
		lines = append(lines, envLine{raw: line, key: key, val: val})
		vals[key] = val
	}
	return lines, vals
}

func unquoteEnvValue(v string) string {
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			inner := v[1 : len(v)-1]
			if v[0] == '"' {
				inner = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(inner)
			}
			return inner
		}
	}
	return v
}

func formatEnvValue(v string) (string, error) {
	if strings.ContainsAny(v, "\r\n\x00") {
		return "", errors.New(i18n.T(".env 字段不能包含换行符或空字节", ".env value must not contain newlines or NUL bytes"))
	}
	if strings.ContainsAny(v, " \t#\"'") {
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v)
		return `"` + escaped + `"`, nil
	}
	return v, nil
}

func updateDotEnv(raw []byte, updates map[string]string, remove map[string]bool) ([]byte, bool, error) {
	lines, _ := parseDotEnv(raw)
	order := []string{"GEMINI_API_KEY", "GOOGLE_GEMINI_BASE_URL", "GEMINI_MODEL"}
	written := map[string]bool{}
	var out []string
	for _, l := range lines {
		if l.key == "" {
			out = append(out, l.raw)
			continue
		}
		if remove[l.key] {
			continue
		}
		if newVal, ok := updates[l.key]; ok {
			formatted, err := formatEnvValue(newVal)
			if err != nil {
				return nil, false, err
			}
			out = append(out, l.key+"="+formatted)
			written[l.key] = true
			continue
		}
		out = append(out, l.raw)
	}
	for _, k := range order {
		if newVal, ok := updates[k]; ok && !written[k] {
			formatted, err := formatEnvValue(newVal)
			if err != nil {
				return nil, false, err
			}
			out = append(out, k+"="+formatted)
			written[k] = true
		}
	}
	hasContent := false
	for _, line := range out {
		if strings.TrimSpace(line) != "" {
			hasContent = true
			break
		}
	}
	if !hasContent {
		return nil, false, nil
	}
	return []byte(strings.Join(out, "\n") + "\n"), true, nil
}

func (w *GeminiWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	norm, err := config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}

	settingsPath := filepath.Join(home, settingsFileName)
	envPath := filepath.Join(home, envFileName)
	origSettings, settingsExisted, err := config.ReadOptional(settingsPath)
	if err != nil {
		return nil, err
	}
	root, _, err := w.readSettings(settingsPath)
	if err != nil {
		return nil, err
	}
	sec := ensureMap(root, "security")
	auth := ensureMap(sec, "auth")
	auth["selectedType"] = authTypeAPIKey
	if norm.Model != "" {
		mdl := ensureMap(root, "model")
		mdl["name"] = norm.Model
	}
	settingsBytes, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	settingsBytes = append(settingsBytes, '\n')

	existingEnv, envExisted, err := config.ReadOptional(envPath)
	if err != nil {
		return nil, err
	}
	updates := map[string]string{"GEMINI_API_KEY": norm.APIKey}
	remove := map[string]bool{"GEMINI_API_KEY_AUTH_MECHANISM": true}
	if strings.EqualFold(strings.TrimRight(norm.BaseURL, "/"), DefaultBaseURL) {
		remove["GOOGLE_GEMINI_BASE_URL"] = true
	} else {
		updates["GOOGLE_GEMINI_BASE_URL"] = norm.BaseURL
	}
	if norm.Model != "" {
		updates["GEMINI_MODEL"] = norm.Model
	} else {
		remove["GEMINI_MODEL"] = true
	}
	envBytes, _, err := updateDotEnv(existingEnv, updates, remove)
	if err != nil {
		return nil, err
	}

	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Gemini CLI",
		BackupDir:         w.BackupDir(),
		Files: []config.StagedWrite{
			{Key: settingsFileName, TargetPath: settingsPath, Scope: config.ScopeConfigHome, OrigData: origSettings, OrigExisted: settingsExisted, NewData: settingsBytes},
			{Key: envFileName, TargetPath: envPath, Scope: config.ScopeConfigHome, OrigData: existingEnv, OrigExisted: envExisted, NewData: envBytes},
		},
	})
	if err != nil {
		return nil, err
	}
	res.BaseURL = norm.BaseURL
	return res, nil
}

func (w *GeminiWriter) Restore(opts config.RestoreOptions) error {
	home, err := w.homeDir()
	if err != nil {
		return err
	}
	return config.RestoreFiles(config.RestoreRequest{
		ClientDisplayName: "Gemini CLI",
		ConfigHome:        home,
		BackupDir:         w.BackupDir(),
		Force:             opts.Force,
	})
}

func (w *GeminiWriter) readDiskConfig() (apiKey, baseURL, model, selectedType string, err error) {
	home, err := w.homeDir()
	if err != nil {
		return "", "", "", "", err
	}
	root, _, err := w.readSettings(filepath.Join(home, settingsFileName))
	if err != nil {
		return "", "", "", "", err
	}
	selectedType = nestedString(root, "security", "auth", "selectedType")
	model = nestedString(root, "model", "name")

	if rawEnv, existed, rErr := config.ReadOptional(filepath.Join(home, envFileName)); rErr == nil && existed {
		_, envVals := parseDotEnv(rawEnv)
		apiKey = strings.TrimSpace(envVals["GEMINI_API_KEY"])
		baseURL = strings.TrimSpace(envVals["GOOGLE_GEMINI_BASE_URL"])
		if m := strings.TrimSpace(envVals["GEMINI_MODEL"]); m != "" {
			model = m
		}
	}
	if apiKey != "" && baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return apiKey, baseURL, model, selectedType, nil
}

func (w *GeminiWriter) ReadLiveProfile() (*config.CurrentConfig, error) {
	apiKey, baseURL, model, _, err := w.readDiskConfig()
	if err != nil || apiKey == "" {
		return nil, err
	}
	return &config.CurrentConfig{BaseURL: baseURL, APIKey: apiKey, Model: model}, nil
}

func (w *GeminiWriter) ReadCurrent() (*config.CurrentConfig, error) {
	return w.ReadLiveProfile()
}

func (w *GeminiWriter) hasValidOAuthCreds(home string) bool {
	raw, existed, err := config.ReadOptional(filepath.Join(home, oauthCredsFileName))
	if err != nil || !existed || len(strings.TrimSpace(string(raw))) == 0 {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj) == 0 {
		return false
	}
	for _, k := range []string{"access_token", "refresh_token", "id_token"} {
		if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func (w *GeminiWriter) InspectAuth() (config.AuthStatus, error) {
	home, err := w.homeDir()
	if err != nil {
		return config.AuthStatus{}, err
	}
	apiKey, baseURL, model, selectedType, err := w.readDiskConfig()
	if err != nil {
		return config.AuthStatus{}, err
	}
	oauthPresent := w.hasValidOAuthCreds(home)
	st := config.AuthStatus{
		BaseURL:       baseURL,
		Model:         model,
		KeyConfigured: apiKey != "",
		OAuthPresent:  oauthPresent,
	}

	var envConflicts []string
	for _, name := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_USE_VERTEXAI"} {
		if w.lookupEnv(name) != "" {
			envConflicts = append(envConflicts, name)
		}
	}

	if apiKey != "" && selectedType == authTypeOAuth {
		st.State = config.CredConflict
		st.ConflictReason = i18n.T(
			"~/.gemini/.env 中存在 GEMINI_API_KEY，但 settings.json 设为 oauth-personal。",
			"GEMINI_API_KEY is set in ~/.gemini/.env while settings.json selects oauth-personal.",
		)
		return st, nil
	}
	if len(envConflicts) > 0 && (selectedType == authTypeOAuth || (apiKey == "" && oauthPresent)) {
		st.State = config.CredConflict
		st.ConflictReason = i18n.Tf(
			"检测到环境变量 %s 可能覆盖官方账号登录状态。",
			"Environment variable(s) %s may override official account login.",
			strings.Join(envConflicts, ", "),
		)
		return st, nil
	}
	if apiKey != "" {
		st.State = config.CredAPIKey
		return st, nil
	}
	if oauthPresent {
		st.State = config.CredOfficialOAuth
		return st, nil
	}
	st.State = config.CredUnconfigured
	return st, nil
}

func (w *GeminiWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	settingsPath := filepath.Join(home, settingsFileName)
	envPath := filepath.Join(home, envFileName)

	origSettings, settingsExisted, err := config.ReadOptional(settingsPath)
	if err != nil {
		return nil, err
	}
	root, _, err := w.readSettings(settingsPath)
	if err != nil {
		return nil, err
	}
	existingEnv, envExisted, err := config.ReadOptional(envPath)
	if err != nil {
		return nil, err
	}
	_, envVals := parseDotEnv(existingEnv)
	hasManagedEnv := false
	for k := range managedEnvKeys {
		if _, ok := envVals[k]; ok {
			hasManagedEnv = true
			break
		}
	}
	selectedType := nestedString(root, "security", "auth", "selectedType")
	if !hasManagedEnv && selectedType == authTypeOAuth {
		return &config.WriteResult{}, nil
	}

	var files []config.StagedWrite
	if settingsExisted || selectedType != authTypeOAuth {
		sec := ensureMap(root, "security")
		auth := ensureMap(sec, "auth")
		auth["selectedType"] = authTypeOAuth
		data, mErr := json.MarshalIndent(root, "", "  ")
		if mErr != nil {
			return nil, mErr
		}
		files = append(files, config.StagedWrite{
			Key: settingsFileName, TargetPath: settingsPath, Scope: config.ScopeConfigHome,
			OrigData: origSettings, OrigExisted: settingsExisted, NewData: append(data, '\n'),
		})
	}
	deleteEmptyEnv := false
	if envExisted && hasManagedEnv {
		newEnv, hasContent, uErr := updateDotEnv(existingEnv, nil, managedEnvKeys)
		if uErr != nil {
			return nil, uErr
		}
		if hasContent {
			files = append(files, config.StagedWrite{
				Key: envFileName, TargetPath: envPath, Scope: config.ScopeConfigHome,
				OrigData: existingEnv, OrigExisted: true, NewData: newEnv,
			})
		} else {
			files = append(files, config.StagedWrite{
				Key: envFileName, TargetPath: envPath, Scope: config.ScopeConfigHome,
				OrigData: existingEnv, OrigExisted: true, SkipWrite: true,
			})
			deleteEmptyEnv = true
		}
	}
	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Gemini CLI",
		BackupDir:         w.BackupDir(),
		Files:             files,
	})
	if err != nil {
		return nil, err
	}
	if deleteEmptyEnv {
		_ = fsutil.RemoveAllWithRetry(envPath)
		res.WrittenPaths = append(res.WrittenPaths, envPath)
	}
	return res, nil
}

func (w *GeminiWriter) ClearOAuthSession() (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	var existing []string
	for _, name := range []string{oauthCredsFileName, accountsFileName} {
		p := filepath.Join(home, name)
		if _, statErr := os.Stat(p); statErr == nil {
			existing = append(existing, p)
		}
	}
	if len(existing) == 0 {
		return &config.WriteResult{}, nil
	}
	bDir := w.BackupDir()
	if err := os.MkdirAll(bDir, 0o700); err != nil {
		return nil, err
	}
	for _, p := range existing {
		bakPath := filepath.Join(bDir, filepath.Base(p)+".bak")
		if _, statErr := os.Stat(bakPath); os.IsNotExist(statErr) {
			if raw, rErr := os.ReadFile(p); rErr == nil {
				_ = fsutil.AtomicWriteFile(bakPath, raw, 0o600)
			}
		}
		if err := fsutil.RemoveAllWithRetry(p); err != nil {
			return nil, err
		}
	}
	return &config.WriteResult{WrittenPaths: existing, BackupDir: bDir}, nil
}
