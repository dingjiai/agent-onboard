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
	"github.com/dingjiai/agent-onboard/internal/ui"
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
	"GEMINI_API_KEY": true, "GOOGLE_GEMINI_BASE_URL": true, "GEMINI_MODEL": true, "GEMINI_API_KEY_AUTH_MECHANISM": true,
}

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

func NewGeminiWriter(home string) *GeminiWriter {
	if trimmed := strings.TrimSpace(home); trimmed != "" {
		home = filepath.Clean(trimmed)
	}
	return &GeminiWriter{Home: home, LookupEnv: os.Getenv}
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
	return append(w.TargetPaths(), filepath.Join(w.Home, oauthCredsFileName), filepath.Join(w.Home, accountsFileName))
}
func (w *GeminiWriter) PreviewDefaults(_ string) ([]config.DefaultPreview, error) { return nil, nil }

type diskState struct {
	home, settingsPath, envPath string
	origSettings, origEnv       []byte
	settingsExisted, envExisted bool
	root                        map[string]any
	envVals                     map[string]string
}

func (w *GeminiWriter) loadDiskState() (*diskState, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	ds := &diskState{home: home, settingsPath: filepath.Join(home, settingsFileName), envPath: filepath.Join(home, envFileName), root: map[string]any{}, envVals: map[string]string{}}
	if ds.origSettings, ds.settingsExisted, err = config.ReadOptional(ds.settingsPath); err != nil {
		return nil, err
	}
	if ds.settingsExisted && len(strings.TrimSpace(string(ds.origSettings))) > 0 {
		if ds.root, err = config.ParseJSONObject(ds.origSettings, ds.settingsPath); err != nil {
			return nil, err
		}
	}
	if ds.origEnv, ds.envExisted, err = config.ReadOptional(ds.envPath); err != nil {
		return nil, err
	}
	if ds.envExisted {
		for _, line := range strings.Split(strings.TrimPrefix(strings.ReplaceAll(string(ds.origEnv), "\r\n", "\n"), "\uFEFF"), "\n") {
			if k, v, ok := splitEnvLine(line); ok {
				ds.envVals[k] = v
			}
		}
	}
	return ds, nil
}

func mapStr(doc map[string]any, path ...string) string {
	v, ok, _ := config.GetMapPath(doc, path)
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func splitEnvLine(line string) (string, string, bool) {
	body := strings.TrimSpace(line)
	if body == "" || strings.HasPrefix(body, "#") {
		return "", "", false
	}
	k, v, ok := strings.Cut(strings.TrimSpace(strings.TrimPrefix(body, "export ")), "=")
	if !ok || strings.TrimSpace(k) == "" {
		return "", "", false
	}
	v = strings.TrimSpace(v)
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		if v[0] == '"' {
			v = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(v[1 : len(v)-1])
		} else {
			v = v[1 : len(v)-1]
		}
	}
	return strings.TrimSpace(k), v, true
}

func updateDotEnv(raw []byte, updates map[string]string, remove map[string]bool) ([]byte, bool, error) {
	fmtVal := func(v string) (string, error) {
		if strings.ContainsAny(v, "\r\n\x00") {
			return "", errors.New(i18n.T(".env 字段不能包含换行符或空字节", ".env value must not contain newlines or NUL bytes"))
		}
		if strings.ContainsAny(v, " \t#\"'") {
			return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`, nil
		}
		return v, nil
	}
	text := strings.TrimPrefix(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\uFEFF")
	written := map[string]bool{}
	var out []string
	if text != "" {
		for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			k, _, ok := splitEnvLine(line)
			if !ok {
				out = append(out, line)
			} else if remove[k] {
				continue
			} else if nv, exists := updates[k]; exists {
				fv, err := fmtVal(nv)
				if err != nil {
					return nil, false, err
				}
				out, written[k] = append(out, k+"="+fv), true
			} else {
				out = append(out, line)
			}
		}
	}
	for _, k := range []string{"GEMINI_API_KEY", "GOOGLE_GEMINI_BASE_URL", "GEMINI_MODEL"} {
		if nv, exists := updates[k]; exists && !written[k] {
			fv, err := fmtVal(nv)
			if err != nil {
				return nil, false, err
			}
			out = append(out, k+"="+fv)
		}
	}
	for _, line := range out {
		if strings.TrimSpace(line) != "" {
			return []byte(strings.Join(out, "\n") + "\n"), true, nil
		}
	}
	return nil, false, nil
}

func (w *GeminiWriter) commitSettingsAndEnv(ds *diskState, writeSettings bool, envData []byte, writeEnv, skipEnv bool) (*config.WriteResult, error) {
	var files []config.StagedWrite
	if writeSettings {
		data, err := config.MarshalJSONObject(ds.root)
		if err != nil {
			return nil, err
		}
		files = append(files, config.StagedWrite{
			Key: settingsFileName, TargetPath: ds.settingsPath, Scope: config.ScopeConfigHome,
			OrigData: ds.origSettings, OrigExisted: ds.settingsExisted, NewData: data,
		})
	}
	if writeEnv {
		files = append(files, config.StagedWrite{
			Key: envFileName, TargetPath: ds.envPath, Scope: config.ScopeConfigHome,
			OrigData: ds.origEnv, OrigExisted: ds.envExisted, NewData: envData, SkipWrite: skipEnv,
		})
	}
	return config.CommitFiles(config.CommitRequest{ClientDisplayName: "Gemini CLI", BackupDir: w.BackupDir(), Files: files})
}

func (w *GeminiWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	norm, err := config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}
	ds, err := w.loadDiskState()
	if err != nil {
		return nil, err
	}
	if err := config.SetMapPath(ds.root, []string{"security", "auth", "selectedType"}, authTypeAPIKey); err != nil {
		return nil, err
	}
	if norm.Model != "" {
		if err := config.SetMapPath(ds.root, []string{"model", "name"}, norm.Model); err != nil {
			return nil, err
		}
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
	envBytes, _, err := updateDotEnv(ds.origEnv, updates, remove)
	if err != nil {
		return nil, err
	}
	res, err := w.commitSettingsAndEnv(ds, true, envBytes, true, false)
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
	return config.RestoreFiles(config.RestoreRequest{ClientDisplayName: "Gemini CLI", ConfigHome: home, BackupDir: w.BackupDir(), Force: opts.Force})
}

func (ds *diskState) parsedProfile() (apiKey, baseURL, model, selectedType string) {
	selectedType, model = mapStr(ds.root, "security", "auth", "selectedType"), mapStr(ds.root, "model", "name")
	apiKey, baseURL = strings.TrimSpace(ds.envVals["GEMINI_API_KEY"]), strings.TrimSpace(ds.envVals["GOOGLE_GEMINI_BASE_URL"])
	if m := strings.TrimSpace(ds.envVals["GEMINI_MODEL"]); m != "" {
		model = m
	}
	if apiKey != "" && baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return
}

func (w *GeminiWriter) ReadLiveProfile() (*config.CurrentConfig, error) {
	ds, err := w.loadDiskState()
	if err != nil {
		return nil, err
	}
	if apiKey, baseURL, model, _ := ds.parsedProfile(); apiKey != "" {
		return &config.CurrentConfig{BaseURL: baseURL, APIKey: apiKey, Model: model}, nil
	}
	return nil, nil
}

func (w *GeminiWriter) ReadCurrent() (*config.CurrentConfig, error) {
	cfg, err := w.ReadLiveProfile()
	if err != nil || cfg != nil {
		return cfg, err
	}
	return nil, &ui.UserError{
		Title: i18n.T("尚未配置 Gemini CLI API Key", "Gemini CLI API key is not configured"),
		Cause: i18n.T("未在 ~/.gemini/.env 中检测到有效的 GEMINI_API_KEY。", "No valid GEMINI_API_KEY was found in ~/.gemini/.env."),
		Fix:   []string{i18n.T("请先运行 `agent-onboard configure --agent gemini` 或在图形工作台保存 API Key。", "Run `agent-onboard configure --agent gemini` or save an API key in the GUI workbench first.")},
	}
}

func (w *GeminiWriter) hasValidOAuthCreds(home string) bool {
	raw, existed, err := config.ReadOptional(filepath.Join(home, oauthCredsFileName))
	var obj map[string]any
	if err != nil || !existed || json.Unmarshal(raw, &obj) != nil {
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
	ds, err := w.loadDiskState()
	if err != nil {
		return config.AuthStatus{}, err
	}
	apiKey, baseURL, model, selectedType := ds.parsedProfile()
	oauthPresent := w.hasValidOAuthCreds(ds.home)
	st := config.AuthStatus{BaseURL: baseURL, Model: model, KeyConfigured: apiKey != "", OAuthPresent: oauthPresent}
	lookup := w.LookupEnv
	if lookup == nil {
		lookup = os.Getenv
	}
	var envConflicts []string
	for _, name := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_USE_VERTEXAI"} {
		if strings.TrimSpace(lookup(name)) != "" {
			envConflicts = append(envConflicts, name)
		}
	}
	switch {
	case apiKey != "" && selectedType == authTypeOAuth:
		st.State, st.ConflictReason = config.CredConflict, i18n.T("~/.gemini/.env 中存在 GEMINI_API_KEY，但 settings.json 设为 oauth-personal。", "GEMINI_API_KEY is set in ~/.gemini/.env while settings.json selects oauth-personal.")
	case len(envConflicts) > 0 && (selectedType == authTypeOAuth || (apiKey == "" && oauthPresent)):
		st.State, st.ConflictReason = config.CredConflict, i18n.Tf("检测到环境变量 %s 可能覆盖官方账号登录状态。", "Environment variable(s) %s may override official account login.", strings.Join(envConflicts, ", "))
	case apiKey != "":
		st.State = config.CredAPIKey
	case oauthPresent:
		st.State = config.CredOfficialOAuth
	default:
		st.State = config.CredUnconfigured
	}
	return st, nil
}

func (w *GeminiWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	ds, err := w.loadDiskState()
	if err != nil {
		return nil, err
	}
	hasManagedEnv := false
	for k := range managedEnvKeys {
		if _, ok := ds.envVals[k]; ok {
			hasManagedEnv = true
			break
		}
	}
	selectedType := mapStr(ds.root, "security", "auth", "selectedType")
	if !hasManagedEnv && selectedType == authTypeOAuth {
		return &config.WriteResult{}, nil
	}
	writeSettings := ds.settingsExisted || selectedType != authTypeOAuth
	if writeSettings {
		if err := config.SetMapPath(ds.root, []string{"security", "auth", "selectedType"}, authTypeOAuth); err != nil {
			return nil, err
		}
	}
	var envData []byte
	writeEnv, deleteEmptyEnv := false, false
	if ds.envExisted && hasManagedEnv {
		var hasContent bool
		if envData, hasContent, err = updateDotEnv(ds.origEnv, nil, managedEnvKeys); err != nil {
			return nil, err
		}
		writeEnv, deleteEmptyEnv = true, !hasContent
	}
	res, err := w.commitSettingsAndEnv(ds, writeSettings, envData, writeEnv, deleteEmptyEnv)
	if err != nil {
		return nil, err
	}
	if deleteEmptyEnv {
		_ = fsutil.RemoveAllWithRetry(ds.envPath)
		res.WrittenPaths = append(res.WrittenPaths, ds.envPath)
	}
	return res, nil
}

func (w *GeminiWriter) ClearOAuthSession() (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, name := range []string{oauthCredsFileName, accountsFileName} {
		p := filepath.Join(home, name)
		if _, statErr := os.Stat(p); statErr == nil {
			if err := fsutil.RemoveAllWithRetry(p); err != nil {
				return nil, err
			}
			removed = append(removed, p)
		}
	}
	return &config.WriteResult{WrittenPaths: removed}, nil
}
