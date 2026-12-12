package antigravity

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

var (
	_ config.Writer                = (*AntigravityWriter)(nil)
	_ config.AuthInspector         = (*AntigravityWriter)(nil)
	_ config.LiveProfileReader     = (*AntigravityWriter)(nil)
	_ config.OfficialLoginPreparer = (*AntigravityWriter)(nil)
	_ config.PostRollbackSyncer    = (*AntigravityWriter)(nil)

	checkKeyringFn         func(configDir string) bool
	lookupEnvFn            func(key string) (string, bool)
	projectPlatformEnvHook func(configDir, backupDir, envPath string, isRestore bool) error
)

// SetTestHooks overrides platform keyring, env lookup, and env projection hooks for isolated tests.
// Call the returned function (e.g. via t.Cleanup) to restore previous hooks.
func SetTestHooks(
	keyringFn func(configDir string) bool,
	envFn func(key string) (string, bool),
	projectFn func(configDir, backupDir, envPath string, isRestore bool) error,
) func() {
	origKeyring, origLookup, origProject := checkKeyringFn, lookupEnvFn, projectPlatformEnvHook
	checkKeyringFn, lookupEnvFn, projectPlatformEnvHook = keyringFn, envFn, projectFn
	return func() {
		checkKeyringFn, lookupEnvFn, projectPlatformEnvHook = origKeyring, origLookup, origProject
	}
}

const (
	unixRCFenceBegin = "# >>> agent-onboard-antigravity >>>"
	unixRCFenceEnd   = "# <<< agent-onboard-antigravity <<<"
)

var shellDQEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")

// AntigravityWriter manages ~/.gemini/antigravity-cli/settings.json and
// ~/.gemini/antigravity-cli/.agent-onboard.env (0600), projecting managed env vars
// to HKCU\Environment (Windows) or a secret-free shell RC fence (Unix).
type AntigravityWriter struct {
	configDir string
	backupDir string
}

// NewWriter creates an AntigravityWriter rooted at configDir (defaults to ~/.gemini/antigravity-cli).
func NewWriter(configDir string) *AntigravityWriter {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			dir = filepath.Join(home, ".gemini", "antigravity-cli")
		}
	}
	return &AntigravityWriter{
		configDir: dir,
		backupDir: filepath.Join(dir, config.BackupDirName),
	}
}

func (w *AntigravityWriter) ClientID() string { return TargetID }

func (w *AntigravityWriter) settingsPath() string {
	return filepath.Join(w.configDir, settingsFileName)
}

func (w *AntigravityWriter) envPath() string {
	return filepath.Join(w.configDir, envFileName)
}

func (w *AntigravityWriter) TargetPaths() []string {
	return []string{w.settingsPath(), w.envPath()}
}

func (w *AntigravityWriter) BackupDir() string {
	return w.backupDir
}

func (w *AntigravityWriter) PreviewDefaults(_ string) ([]config.DefaultPreview, error) {
	return nil, nil
}

func (w *AntigravityWriter) lookupEnv(key string) (string, bool) {
	if lookupEnvFn != nil {
		return lookupEnvFn(key)
	}
	return os.LookupEnv(key)
}

func hasNonEmptyOAuthTokenFile(configDir string) bool {
	if strings.TrimSpace(configDir) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(configDir, oauthTokenFileName))
	return err == nil && !info.IsDir() && info.Size() > 0
}

func (w *AntigravityWriter) readSettingsMap() (map[string]any, bool, error) {
	raw, err := os.ReadFile(w.settingsPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{}, false, nil
		}
		return nil, false, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return map[string]any{}, true, nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return nil, true, fmt.Errorf(i18n.T("解析 Antigravity settings.json 失败：%w", "failed to parse Antigravity settings.json: %w"), err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, true, nil
}

func readManagedEnvFile(path string) (apiKey, baseURL string, exists bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		t = strings.TrimPrefix(t, "export ")
		k, v, ok := strings.Cut(t, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = unquoteEnvValue(strings.TrimSpace(v))
		switch k {
		case envKeyAPIKey:
			apiKey = v
		case envKeyBaseURL:
			baseURL = v
		}
	}
	return apiKey, baseURL, true, nil
}

func unquoteEnvValue(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		inner := v[1 : len(v)-1]
		return strings.NewReplacer(`\"`, `"`, `\$`, `$`, "\\`", "`", `\\`, `\`).Replace(inner)
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return v[1 : len(v)-1]
	}
	return v
}

func formatManagedEnvFile(apiKey, baseURL string) []byte {
	var b strings.Builder
	b.WriteString("# Managed by agent-onboard (mode 0600). Do not commit.\n")
	b.WriteString("export " + envKeyAPIKey + `="` + shellDQEscaper.Replace(apiKey) + "\"\n")
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmedBase != "" && !strings.EqualFold(trimmedBase, DefaultBaseURL) {
		b.WriteString("export " + envKeyBaseURL + `="` + shellDQEscaper.Replace(baseURL) + "\"\n")
	}
	return []byte(b.String())
}

func (w *AntigravityWriter) effectiveAPIKeyAndBaseURL() (apiKey, baseURL string, managedEnvExists bool, err error) {
	apiKey, baseURL, managedEnvExists, err = readManagedEnvFile(w.envPath())
	if err != nil {
		return "", "", false, err
	}
	if strings.TrimSpace(apiKey) == "" {
		if v, ok := w.lookupEnv(envKeyAPIKey); ok && strings.TrimSpace(v) != "" {
			apiKey = strings.TrimSpace(v)
		}
	}
	if strings.TrimSpace(baseURL) == "" {
		if v, ok := w.lookupEnv(envKeyBaseURL); ok && strings.TrimSpace(v) != "" {
			baseURL = strings.TrimSpace(v)
		}
	}
	return apiKey, baseURL, managedEnvExists, nil
}

// ReadCurrent reads the active Antigravity API Key configuration from disk/env.
func (w *AntigravityWriter) ReadCurrent() (*config.CurrentConfig, error) {
	settings, _, err := w.readSettingsMap()
	if err != nil {
		return nil, err
	}
	modelProvider, _ := settings["modelProvider"].(string)
	if !strings.EqualFold(strings.TrimSpace(modelProvider), providerValueGemini) {
		return nil, errors.New(i18n.T("Antigravity CLI 当前未处于 API Key 模式", "Antigravity CLI is not configured in API Key mode"))
	}
	apiKey, baseURL, _, err := w.effectiveAPIKeyAndBaseURL()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New(i18n.T("未找到有效的 GEMINI_API_KEY", "no active GEMINI_API_KEY found"))
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultBaseURL
	}
	model, _ := settings["model"].(string)
	return &config.CurrentConfig{
		BaseURL:  strings.TrimSpace(baseURL),
		APIKey:   strings.TrimSpace(apiKey),
		Model:    strings.TrimSpace(model),
		AuthMode: config.AuthModeXAPIKey,
	}, nil
}

// ReadLiveProfile implements config.LiveProfileReader for lossless vault snapshots.
func (w *AntigravityWriter) ReadLiveProfile() (*config.CurrentConfig, error) {
	return w.ReadCurrent()
}

// InspectAuth evaluates the 4-state authentication model for Antigravity CLI.
func (w *AntigravityWriter) InspectAuth() (config.AuthStatus, error) {
	settings, _, err := w.readSettingsMap()
	if err != nil {
		return config.AuthStatus{}, err
	}
	apiKey, baseURL, _, err := w.effectiveAPIKeyAndBaseURL()
	if err != nil {
		return config.AuthStatus{}, err
	}
	modelProvider, _ := settings["modelProvider"].(string)
	modelProvider = strings.TrimSpace(modelProvider)
	model, _ := settings["model"].(string)
	model = strings.TrimSpace(model)
	oauthPresent := checkPlatformKeyring(w.configDir)

	if strings.EqualFold(modelProvider, providerValueGemini) {
		if strings.TrimSpace(baseURL) == "" {
			baseURL = DefaultBaseURL
		}
		if strings.TrimSpace(apiKey) != "" {
			return config.AuthStatus{
				State:         config.CredAPIKey,
				BaseURL:       strings.TrimSpace(baseURL),
				Model:         model,
				AuthMode:      config.AuthModeXAPIKey,
				OAuthPresent:  oauthPresent,
				KeyConfigured: true,
			}, nil
		}
		return config.AuthStatus{
			State:         config.CredConflict,
			BaseURL:       strings.TrimSpace(baseURL),
			Model:         model,
			AuthMode:      config.AuthModeXAPIKey,
			OAuthPresent:  oauthPresent,
			KeyConfigured: false,
			ConflictReason: i18n.T(
				"settings.json 已启用 modelProvider=\"gemini\"，但缺少 GEMINI_API_KEY，直接运行 agy 会报错退出；请补填 API Key 或切换回官方账号登录。",
				`settings.json sets modelProvider="gemini" but GEMINI_API_KEY is missing, which causes agy to fail on launch; provide an API Key or switch back to official login.`,
			),
		}, nil
	}

	if oauthPresent {
		return config.AuthStatus{
			State:         config.CredOfficialOAuth,
			Model:         model,
			OAuthPresent:  true,
			KeyConfigured: false,
		}, nil
	}
	return config.AuthStatus{
		State:         config.CredUnconfigured,
		Model:         model,
		OAuthPresent:  false,
		KeyConfigured: false,
	}, nil
}

// Write saves API Key mode offline verbatim to settings.json + 0600 .agent-onboard.env and projects platform env.
func (w *AntigravityWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	opts.AllowEmptyModel = true
	if strings.TrimSpace(opts.BaseURL) == "" {
		opts.BaseURL = DefaultBaseURL
	}
	norm, err := config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}

	origSettings, settingsStatErr := os.ReadFile(w.settingsPath())
	settingsExisted := settingsStatErr == nil
	origEnv, envStatErr := os.ReadFile(w.envPath())
	envExisted := envStatErr == nil

	settings, _, err := w.readSettingsMap()
	if err != nil {
		return nil, err
	}
	settings["modelProvider"] = providerValueGemini
	if norm.Model != "" {
		settings["model"] = norm.Model
	} else {
		delete(settings, "model")
	}
	settingsJSON, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, err
	}
	settingsJSON = append(settingsJSON, '\n')
	envBytes := formatManagedEnvFile(norm.APIKey, norm.BaseURL)

	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Antigravity CLI",
		BackupDir:         w.backupDir,
		Files: []config.StagedWrite{
			{
				Key:         settingsFileName,
				TargetPath:  w.settingsPath(),
				Scope:       config.ScopeConfigHome,
				OrigData:    origSettings,
				OrigExisted: settingsExisted,
				NewData:     settingsJSON,
			},
			{
				Key:         envFileName,
				TargetPath:  w.envPath(),
				Scope:       config.ScopeConfigHome,
				OrigData:    origEnv,
				OrigExisted: envExisted,
				NewData:     envBytes,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	res.BaseURL = norm.BaseURL
	if err := projectPlatformEnv(w.configDir, w.backupDir, w.envPath(), false); err != nil {
		return nil, err
	}
	return res, nil
}

// PrepareOfficialLogin removes modelProvider="gemini" and .agent-onboard.env, then syncs platform env.
func (w *AntigravityWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	origSettings, settingsStatErr := os.ReadFile(w.settingsPath())
	settingsExisted := settingsStatErr == nil
	origEnv, envStatErr := os.ReadFile(w.envPath())
	envExisted := envStatErr == nil

	settings, _, err := w.readSettingsMap()
	if err != nil {
		return nil, err
	}

	_, hasProvider := settings["modelProvider"]
	if !hasProvider && !envExisted {
		return &config.WriteResult{BackupDir: w.backupDir}, nil
	}

	var staged []config.StagedWrite
	if settingsExisted && hasProvider {
		delete(settings, "modelProvider")
		raw, mErr := json.MarshalIndent(settings, "", "  ")
		if mErr != nil {
			return nil, mErr
		}
		staged = append(staged, config.StagedWrite{
			Key:         settingsFileName,
			TargetPath:  w.settingsPath(),
			Scope:       config.ScopeConfigHome,
			OrigData:    origSettings,
			OrigExisted: true,
			NewData:     append(raw, '\n'),
		})
	}
	if envExisted {
		staged = append(staged, config.StagedWrite{
			Key:         envFileName,
			TargetPath:  w.envPath(),
			Scope:       config.ScopeConfigHome,
			OrigData:    origEnv,
			OrigExisted: true,
			Delete:      true,
		})
	}

	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Antigravity CLI",
		BackupDir:         w.backupDir,
		Files:             staged,
	})
	if err != nil {
		return nil, err
	}
	if err := projectPlatformEnv(w.configDir, w.backupDir, w.envPath(), false); err != nil {
		return nil, err
	}
	return res, nil
}

// Restore restores backed-up settings.json / .agent-onboard.env and cleans up platform env projection.
func (w *AntigravityWriter) Restore(opts config.RestoreOptions) error {
	userHome, _ := os.UserHomeDir()
	if err := config.RestoreFiles(config.RestoreRequest{
		ClientDisplayName: "Antigravity CLI",
		ConfigHome:        w.configDir,
		UserHome:          userHome,
		BackupDir:         w.backupDir,
		Force:             opts.Force,
	}); err != nil {
		return err
	}
	return projectPlatformEnv(w.configDir, w.backupDir, w.envPath(), true)
}

// SyncPlatformState re-projects platform env vars / shell RC fence to match on-disk .agent-onboard.env.
func (w *AntigravityWriter) SyncPlatformState() error {
	return projectPlatformEnv(w.configDir, w.backupDir, w.envPath(), false)
}

// syncUnixAntigravityRCFence maintains a secret-free shell RC fence sourcing .agent-onboard.env.
func syncUnixAntigravityRCFence(homeDir, goos, shellEnv, envPath string, active bool) error {
	home := strings.TrimSpace(homeDir)
	if home == "" {
		return nil
	}
	lowOS := strings.ToLower(strings.TrimSpace(goos))
	primary, optional := []string{".bashrc", ".profile"}, []string{".zshrc", ".bash_profile"}
	if lowOS == "darwin" {
		primary, optional = []string{".zshrc"}, []string{".bash_profile", ".bashrc", ".profile"}
	} else if strings.EqualFold(filepath.Base(strings.TrimSpace(shellEnv)), "zsh") {
		primary, optional = []string{".zshrc", ".profile"}, []string{".bashrc", ".bash_profile"}
	}

	var files []string
	for i, name := range append(primary, optional...) {
		p := filepath.Join(home, name)
		if _, err := os.Stat(p); err == nil || (active && i < len(primary)) {
			files = append(files, p)
		}
	}

	sourceTarget := "$HOME/.gemini/antigravity-cli/" + envFileName
	if strings.TrimSpace(envPath) != "" {
		defaultEnv := filepath.Join(home, ".gemini", "antigravity-cli", envFileName)
		if filepath.Clean(envPath) != filepath.Clean(defaultEnv) {
			sourceTarget = shellDQEscaper.Replace(envPath)
		}
	}
	block := ""
	if active {
		block = unixRCFenceBegin + "\n" +
			`[ -f "` + sourceTarget + `" ] && . "` + sourceTarget + "\"\n" +
			unixRCFenceEnd + "\n"
	}

	for _, p := range files {
		raw, rErr := os.ReadFile(p)
		if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
			return rErr
		}
		stripped, had := stripUnixAntigravityFence(string(raw))
		if !active && !had {
			continue
		}
		if !active && strings.TrimSpace(stripped) == "" {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		next := stripped
		if active {
			if next = block; strings.TrimSpace(stripped) != "" {
				next = strings.TrimRight(stripped, "\n") + "\n\n" + block
			}
		}
		if next != string(raw) || rErr != nil {
			if err := fsutil.AtomicWriteFile(p, []byte(next), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

func stripUnixAntigravityFence(content string) (string, bool) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	before, rest, ok := strings.Cut(norm, unixRCFenceBegin)
	if !ok {
		return norm, false
	}
	_, after, ok := strings.Cut(rest, unixRCFenceEnd)
	if !ok {
		return norm, false
	}
	res := strings.Trim(strings.TrimRight(before, "\n")+"\n"+strings.TrimLeft(after, "\n"), "\n")
	if strings.TrimSpace(res) == "" {
		return "", true
	}
	return res + "\n", true
}
