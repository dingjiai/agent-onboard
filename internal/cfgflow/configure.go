package cfgflow

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// ConfigureOptions controls offline local configuration and restore behavior.
type ConfigureOptions struct {
	Agent        string
	BaseURL      string
	Model        string
	AuthMode     string
	WorkspaceDir string
	Yes          bool
	Restore      bool
	Force        bool
}

// DirectConfigureInput supplies explicit connection values for offline verbatim config writes.
type DirectConfigureInput struct {
	Agent        string
	BaseURL      string
	APIKey       string
	Model        string
	OpusModel    string
	SonnetModel  string
	HaikuModel   string
	AuthMode     string
	WorkspaceDir string
	Presets      map[string]bool
}

// Runner performs strictly offline configuration writes, backup/restore, and local 0600 vault operations.
// It never performs network I/O or installs runtimes.
type Runner struct {
	Version        string
	UI             *ui.Printer
	Registry       *agent.Registry
	AppHome        string
	AgentHomes     map[string]string
	AgentHomeRoot  string
	TargetOS       string
	ConfigWriterFn func(home string) config.Writer
	WithLock       func(fn func() error) error
}

func (r *Runner) withLock(fn func() error) error {
	if r.WithLock != nil {
		return r.WithLock(fn)
	}
	return fn()
}

func (r *Runner) registry() *agent.Registry {
	if r.Registry != nil {
		return r.Registry
	}
	return agent.NewRegistry()
}

func (r *Runner) targetOS() string {
	if strings.TrimSpace(r.TargetOS) != "" {
		return strings.TrimSpace(r.TargetOS)
	}
	return runtime.GOOS
}

func (r *Runner) offlineDeps(a agent.Adapter) agent.RuntimeDeps {
	deps := agent.RuntimeDeps{AppHome: r.AppHome, TargetOS: r.targetOS()}
	agent.AttachConfigOverrides(&deps, r.registry(), a, r.AgentHomes, r.AgentHomeRoot, r.ConfigWriterFn)
	return deps
}

func (r *Runner) loadOrRecoverState() (*state.State, error) {
	return state.LoadOrRecover(r.AppHome, r.Version, r.registry().IDs(), func() {
		if r.UI != nil {
			r.UI.Warn(i18n.T(
				"检测到状态文件 state.json 已损坏，已备份为 state.json.corrupt 并按磁盘现状重建托管状态。",
				"state.json is corrupt; backed up to state.json.corrupt and rebuilt managed state from disk.",
			))
		}
	})
}

func isAnthropicProtocol(meta agent.Meta) bool {
	return strings.EqualFold(strings.TrimSpace(string(meta.Protocol)), "anthropic_messages")
}

func defaultAnthropicAuthMode(baseURL string) config.AuthMode {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return config.AuthModeXAPIKey
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" {
		if !strings.Contains(raw, "://") {
			u, err = url.Parse("https://" + raw)
		}
	}
	if err == nil && strings.TrimSpace(u.Hostname()) != "" && !strings.EqualFold(u.Hostname(), "api.anthropic.com") {
		return config.AuthModeBearer
	}
	return config.AuthModeXAPIKey
}

func resolveEffectiveAuthMode(meta agent.Meta, explicit, baseURL string, saved *config.CurrentConfig) config.AuthMode {
	if !isAnthropicProtocol(meta) {
		return config.AuthModeDefault
	}
	switch config.AuthMode(strings.ToLower(strings.TrimSpace(explicit))) {
	case config.AuthModeBearer:
		return config.AuthModeBearer
	case config.AuthModeXAPIKey:
		return config.AuthModeXAPIKey
	}
	if saved != nil && saved.AuthMode != "" && config.SameOrigin(saved.BaseURL, baseURL) {
		return saved.AuthMode
	}
	return defaultAnthropicAuthMode(baseURL)
}

func recordTargetBackupMeta(st *state.State, adapter agent.Adapter, deps agent.RuntimeDeps, backupDir string) bool {
	if st == nil || adapter == nil || strings.TrimSpace(backupDir) == "" {
		return false
	}
	tg := st.EnsureTarget(adapter.Meta().ID)
	scope := agent.AuthScope(adapter)
	if tg.AuthScope == "" {
		tg.AuthScope = scope
	}
	if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
		tg.ConfigHome = cfgHome
	}
	tg.BackupDir = backupDir
	return true
}

func clearScopeBackupDirs(st *state.State, scope, matchBackupDir string) bool {
	if st == nil || strings.TrimSpace(scope) == "" {
		return false
	}
	changed := false
	for id, tg := range st.Targets {
		if tg == nil {
			continue
		}
		tgScope := strings.TrimSpace(tg.AuthScope)
		if tgScope == "" {
			if recipe, ok := catalog.GetTargetRecipe(id); ok {
				tgScope = strings.TrimSpace(recipe.AuthScope)
			}
		}
		if !strings.EqualFold(tgScope, scope) {
			continue
		}
		if matchBackupDir != "" && tg.BackupDir != matchBackupDir {
			continue
		}
		if tg.BackupDir != "" {
			tg.BackupDir = ""
			changed = true
		}
		if !tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) == "" && len(tg.PathEntries) == 0 {
			delete(st.Targets, id)
			changed = true
		}
	}
	return changed
}

func (r *Runner) loadReusableProfile(adapter agent.Adapter, w config.Writer) (*config.CurrentConfig, bool) {
	if live := config.ReadLiveProfile(w); live != nil {
		return live, strings.HasPrefix(strings.ToLower(strings.TrimSpace(live.BaseURL)), "http://")
	}
	if adapter != nil {
		if prof, err := profile.Load(r.AppHome, agent.AuthScope(adapter)); err == nil && prof != nil {
			return &config.CurrentConfig{
				BaseURL:     prof.BaseURL,
				APIKey:      prof.APIKey,
				Model:       prof.Model,
				OpusModel:   prof.OpusModel,
				SonnetModel: prof.SonnetModel,
				HaikuModel:  prof.HaikuModel,
				AuthMode:    prof.AuthMode,
			}, prof.AllowInsecureHTTP
		}
	}
	return nil, false
}

// ReadSavedAPIKey reads the saved API key for adapter from live config or the 0600 local vault.
// Strictly read-only with zero disk writes and zero log output.
func (r *Runner) ReadSavedAPIKey(adapter agent.Adapter) (string, bool) {
	if adapter == nil {
		return "", false
	}
	w, _ := adapter.Config(r.offlineDeps(adapter))
	saved, _ := r.loadReusableProfile(adapter, w)
	if saved == nil {
		return "", false
	}
	key := strings.TrimSpace(saved.APIKey)
	return key, key != ""
}

func changedBaseURLErr(fix string) *ui.UserError {
	return &ui.UserError{
		Title: i18n.T("已更换接口地址，请重新输入 API Key", "Base URL changed; please enter API Key"),
		Cause: i18n.T("为防止本机旧密钥被自动发送到新的接口地址，更换 BaseURL 时禁止留空复用旧密钥。", "To prevent leaking an existing key to a new endpoint, reusing a saved key across different Base URLs is disallowed."),
		Fix:   []string{fix},
	}
}

// ConfigureDirect writes agent configuration strictly offline and verbatim.
func (r *Runner) ConfigureDirect(_ context.Context, adapter agent.Adapter, req DirectConfigureInput) (*config.WriteResult, error) {
	var res *config.WriteResult
	err := r.withLock(func() error {
		deps := r.offlineDeps(adapter)
		writer, err := adapter.Config(deps)
		if err != nil {
			return err
		}

		savedCfg, _ := r.loadReusableProfile(adapter, writer)
		baseURL := strings.TrimSpace(req.BaseURL)
		apiKey := strings.TrimSpace(req.APIKey)
		model := strings.TrimSpace(req.Model)
		if apiKey != "" && r.UI != nil {
			r.UI.RegisterSecret(apiKey)
		}

		if baseURL == "" && savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" {
			baseURL = strings.TrimSpace(savedCfg.BaseURL)
		}
		if apiKey == "" && savedCfg != nil && strings.TrimSpace(savedCfg.APIKey) != "" {
			if !config.SameOrigin(savedCfg.BaseURL, baseURL) {
				return changedBaseURLErr(i18n.T("请填写新接口地址对应的 API Key 后再保存。", "Enter the API Key for the new Base URL before saving."))
			}
			apiKey = strings.TrimSpace(savedCfg.APIKey)
			if r.UI != nil {
				r.UI.RegisterSecret(apiKey)
			}
		}

		authMode := resolveEffectiveAuthMode(adapter.Meta(), req.AuthMode, baseURL, savedCfg)
		res, err = r.commitOfflineConfiguration(adapter, deps, writer, config.WriteOptions{
			BaseURL: baseURL, APIKey: apiKey, Model: model,
			OpusModel: strings.TrimSpace(req.OpusModel), SonnetModel: strings.TrimSpace(req.SonnetModel), HaikuModel: strings.TrimSpace(req.HaikuModel),
			TargetOS: r.targetOS(), AuthMode: authMode,
			AllowEmptyModel: true, WorkspaceDir: req.WorkspaceDir, Locale: i18n.Current(), PresetPrefs: req.Presets,
		}, req.Presets != nil)
		return err
	})
	return res, err
}

// RunConfigure performs strictly offline, verbatim local configuration (or backup restore).
func (r *Runner) RunConfigure(_ context.Context, adapter agent.Adapter, opts ConfigureOptions) error {
	return r.withLock(func() error {
		if opts.Restore {
			_, err := r.runRestoreInternal(adapter, opts)
			return err
		}

		meta := adapter.Meta()
		targetOS := r.targetOS()
		deps := r.offlineDeps(adapter)
		writer, err := adapter.Config(deps)
		if err != nil {
			return err
		}

		for _, envVar := range meta.ConflictEnvVars {
			if trimmed := strings.TrimSpace(envVar); trimmed != "" && strings.TrimSpace(os.Getenv(trimmed)) != "" {
				r.UI.Warn(i18n.Tf("检测到当前终端环境中已设置 %s，可能与即将写入的 %s 配置凭证冲突；如连接异常请取消该环境变量后重开终端。", "Environment variable %s is set and may conflict with %s config credentials; unset it and reopen your terminal if auth fails.", trimmed, meta.DisplayName))
			}
		}

		r.UI.Info(i18n.Tf("说明：API Key 只会离线原样写入你本机的 %s 配置目录，不发起任何网络请求，绝不上传。", "Note: Your API Key is saved offline verbatim to your local %s config directory with zero network requests.", meta.DisplayName))

		savedCfg, _ := r.loadReusableProfile(adapter, writer)

		baseURL := strings.TrimSpace(opts.BaseURL)
		if baseURL == "" {
			baseURL = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_BASE_URL"))
		}
		if baseURL == "" {
			if !r.UI.IsTTY() || opts.Yes {
				if savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" {
					baseURL = strings.TrimSpace(savedCfg.BaseURL)
				} else {
					return &ui.UserError{
						Title: i18n.T("缺少 API 接口地址（BaseURL）", "Missing API Base URL"),
						Cause: i18n.T("未提供 BaseURL 参数且本机无已保存配置。", "No Base URL was provided and no saved profile exists."),
						Fix:   []string{i18n.T("请通过 --base-url <URL> 或环境变量 AGENT_ONBOARD_BASE_URL 传入接口地址后重试。", "Pass --base-url <URL> or set AGENT_ONBOARD_BASE_URL and try again.")},
					}
				}
			} else {
				basePrompt := i18n.T("请输入 API 接口地址（BaseURL，原样写入）：", "Enter API Base URL (written verbatim): ")
				if savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" {
					basePrompt = i18n.Tf("请输入 API 接口地址（直接回车沿用当前地址 %s）：", "Enter API Base URL (press Enter to keep %s): ", strings.TrimSpace(savedCfg.BaseURL))
				}
				raw, pErr := r.UI.PromptLine(basePrompt)
				if pErr != nil {
					return pErr
				}
				baseURL = strings.TrimSpace(raw)
				if baseURL == "" && savedCfg != nil {
					baseURL = strings.TrimSpace(savedCfg.BaseURL)
				}
			}
		}

		apiKey := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_API_KEY"))
		if apiKey != "" {
			r.UI.RegisterSecret(apiKey)
		}
		canReuseSaved := savedCfg != nil && strings.TrimSpace(savedCfg.APIKey) != ""
		sameBase := canReuseSaved && config.SameOrigin(savedCfg.BaseURL, baseURL)

		if apiKey == "" {
			if sameBase && (opts.Yes || !r.UI.IsTTY()) {
				apiKey = strings.TrimSpace(savedCfg.APIKey)
				r.UI.RegisterSecret(apiKey)
				r.UI.Info(i18n.T("未提供新 API Key，已沿用本机已保存的密钥（接口地址未变化）。", "No new API Key provided; reusing saved key for unchanged Base URL."))
			} else if canReuseSaved && !sameBase && (opts.Yes || !r.UI.IsTTY()) {
				return changedBaseURLErr(i18n.T("请通过环境变量 AGENT_ONBOARD_API_KEY 传入新接口地址对应的 API Key 后重试。", "Provide the API Key for the new Base URL via AGENT_ONBOARD_API_KEY and retry."))
			} else if !r.UI.IsTTY() {
				return &ui.UserError{
					Title: i18n.T("非交互模式下缺少 API Key", "Missing API Key in non-interactive mode"),
					Cause: i18n.T("当前终端不可交互，且未检测到环境变量 AGENT_ONBOARD_API_KEY。", "Terminal is non-interactive and AGENT_ONBOARD_API_KEY is not set."),
					Fix:   []string{i18n.T("请设置环境变量 AGENT_ONBOARD_API_KEY 后重试，或在交互终端中运行。", "Set AGENT_ONBOARD_API_KEY and retry, or run in an interactive terminal.")},
				}
			} else {
				keyPrompt := i18n.T("请粘贴你的 API Key（输入时已关闭回显，回车确认）：", "Paste your API Key (input hidden, press Enter): ")
				if sameBase {
					keyPrompt = i18n.T("请粘贴你的 API Key（直接回车沿用本机已保存的密钥）：", "Paste your API Key (press Enter to keep saved key): ")
				}
				rawKey, pErr := r.UI.PromptSecret(keyPrompt)
				if pErr != nil {
					return pErr
				}
				apiKey = strings.TrimSpace(rawKey)
				if apiKey == "" && sameBase {
					apiKey = strings.TrimSpace(savedCfg.APIKey)
					r.UI.Info(i18n.T("未输入新 API Key，已沿用本机已保存的密钥（接口地址未变化）。", "No new API Key entered; reusing saved key for unchanged Base URL."))
				} else if apiKey == "" && canReuseSaved && !sameBase {
					return changedBaseURLErr(i18n.T("请输入新接口地址对应的 API Key 后重试。", "Enter the API Key for the new Base URL and retry."))
				}
				if apiKey != "" {
					r.UI.RegisterSecret(apiKey)
				}
			}
		}

		model := strings.TrimSpace(opts.Model)
		if model == "" && r.UI.IsTTY() && !opts.Yes {
			curModel := ""
			if savedCfg != nil {
				curModel = strings.TrimSpace(savedCfg.Model)
			}
			modelPrompt := i18n.T("请输入默认模型 ID（可留空直接回车）：", "Enter default model ID (optional, press Enter to skip): ")
			if curModel != "" {
				modelPrompt = i18n.Tf("请输入默认模型 ID（直接回车沿用 %s）：", "Enter default model ID (press Enter to keep %s): ", curModel)
			}
			rawModel, pErr := r.UI.PromptLine(modelPrompt)
			if pErr != nil {
				return pErr
			}
			model = strings.TrimSpace(rawModel)
			if model == "" {
				model = curModel
			}
		} else if model == "" && savedCfg != nil && sameBase {
			model = strings.TrimSpace(savedCfg.Model)
		}

		authMode := resolveEffectiveAuthMode(meta, opts.AuthMode, baseURL, savedCfg)

		previews, pErr := writer.PreviewDefaults(targetOS)
		if pErr != nil {
			return pErr
		}
		r.UI.Printf(i18n.T("\n即将离线原样写入以下 %s 配置（写前自动备份原配置）：\n", "\nWriting %s configuration offline verbatim (existing files backed up automatically):\n"), meta.DisplayName)
		r.UI.Printf(i18n.T("  • 目标文件：%s\n", "  • Target files: %s\n"), strings.Join(writer.TargetPaths(), ", "))
		r.UI.Printf(i18n.T("  • 接口地址：%s\n", "  • Base URL: %s\n"), baseURL)
		r.UI.Printf(i18n.T("  • API Key ：%s\n", "  • API Key: %s\n"), redact.MaskSecret(apiKey))
		if isAnthropicProtocol(meta) {
			if authMode == config.AuthModeBearer {
				r.UI.Println(i18n.T("  • 鉴权方式：ANTHROPIC_AUTH_TOKEN（Bearer）", "  • Auth mode: ANTHROPIC_AUTH_TOKEN (Bearer)"))
			} else {
				r.UI.Println(i18n.T("  • 鉴权方式：ANTHROPIC_API_KEY（x-api-key）", "  • Auth mode: ANTHROPIC_API_KEY (x-api-key)"))
			}
		}
		if model != "" {
			r.UI.Printf(i18n.T("  • 默认模型：%s\n", "  • Default model: %s\n"), model)
		}
		for _, p := range previews {
			if label := strings.TrimSpace(p.Label); label != "" {
				r.UI.Printf(i18n.T("  • 开箱优化：%s\n", "  • Default preset: %s\n"), label)
			}
		}

		if !opts.Yes {
			ok, cErr := r.UI.Confirm(i18n.T("\n确认写入配置？输入 y 继续，其他键取消：", "\nWrite configuration? Enter y to continue, anything else to cancel: "))
			if cErr != nil {
				return cErr
			}
			if !ok {
				r.UI.Info(i18n.T("已取消写入，未对本机配置做任何修改。", "Canceled; no local config files were modified."))
				return nil
			}
		}

		var opusModel, sonnetModel, haikuModel string
		if savedCfg != nil && sameBase {
			opusModel = strings.TrimSpace(savedCfg.OpusModel)
			sonnetModel = strings.TrimSpace(savedCfg.SonnetModel)
			haikuModel = strings.TrimSpace(savedCfg.HaikuModel)
		}

		_, err = r.commitOfflineConfiguration(adapter, deps, writer, config.WriteOptions{
			BaseURL: baseURL, APIKey: apiKey, Model: model,
			OpusModel: opusModel, SonnetModel: sonnetModel, HaikuModel: haikuModel,
			TargetOS: targetOS, AuthMode: authMode,
			AllowEmptyModel: true, WorkspaceDir: strings.TrimSpace(opts.WorkspaceDir), Locale: i18n.Current(),
		}, false)
		return err
	})
}

func (r *Runner) commitOfflineConfiguration(
	adapter agent.Adapter,
	deps agent.RuntimeDeps,
	writer config.Writer,
	writeOpts config.WriteOptions,
	updatePresetPrefs bool,
) (*config.WriteResult, error) {
	meta := adapter.Meta()
	scope := agent.AuthScope(adapter)
	st, stErr := r.loadOrRecoverState()
	if stErr != nil {
		return nil, fmt.Errorf(i18n.T("加载托管状态文件失败：%w", "failed to load state file: %w"), stErr)
	}
	if updatePresetPrefs {
		st.SetScopePresetPrefs(scope, writeOpts.PresetPrefs)
	}
	writeOpts.PresetPrefs = st.ScopePresetPrefs(scope)
	writeOpts.ManagedPresets = st.ScopeManagedPresets(scope)
	if strings.TrimSpace(writeOpts.Locale) == "" {
		writeOpts.Locale = i18n.Current()
	}

	writeRes, err := writer.Write(writeOpts)
	if err != nil {
		return nil, err
	}
	if err := profile.Save(r.AppHome, profile.SavedProfile{
		AgentID: scope, BaseURL: strings.TrimSpace(writeOpts.BaseURL),
		APIKey: strings.TrimSpace(writeOpts.APIKey), Model: strings.TrimSpace(writeOpts.Model),
		OpusModel: strings.TrimSpace(writeOpts.OpusModel), SonnetModel: strings.TrimSpace(writeOpts.SonnetModel), HaikuModel: strings.TrimSpace(writeOpts.HaikuModel),
		AuthMode: writeOpts.AuthMode, AllowInsecureHTTP: strings.HasPrefix(strings.ToLower(strings.TrimSpace(writeOpts.BaseURL)), "http://"),
	}); err != nil {
		return nil, fmt.Errorf(i18n.T("配置已写入，但保存密钥保险箱失败：%w", "config written, but failed to save profile vault: %w"), err)
	}
	writeRes.BaseURL = strings.TrimSpace(writeOpts.BaseURL)
	for _, w := range writeRes.Warnings {
		if trimmed := strings.TrimSpace(w); trimmed != "" {
			r.UI.Warn(trimmed)
		}
	}

	recordTargetBackupMeta(st, adapter, deps, writeRes.BackupDir)
	st.SetScopeManagedPresets(scope, writeRes.ManagedPresets)
	st.MarkTargetStep(meta.ID, "configure")
	st.MarkStep("configure")
	if saveErr := state.Save(r.AppHome, st); saveErr != nil {
		return nil, fmt.Errorf(i18n.T("配置已写入，但保存托管状态文件失败：%w", "config written, but failed to save state file: %w"), saveErr)
	}
	r.UI.OK(i18n.T("配置已离线保存！备份保存在：", "Configuration saved offline! Backup stored at: ") + writeRes.BackupDir)
	return writeRes, nil
}

// ApplyPresets persists optional user preset overrides (when updatePrefs is true) and
// applies/retracts toggleable presets strictly offline with first-touch backup protection.
func (r *Runner) ApplyPresets(adapter agent.Adapter, workspaceDir string, prefs map[string]bool, updatePrefs bool) (*config.WriteResult, error) {
	if adapter == nil {
		return nil, nil
	}
	var out *config.WriteResult
	err := r.withLock(func() error {
		deps := r.offlineDeps(adapter)
		writer, wErr := adapter.Config(deps)
		if wErr != nil || writer == nil {
			return wErr
		}
		st, stErr := r.loadOrRecoverState()
		if stErr != nil {
			return stErr
		}
		scope := agent.AuthScope(adapter)
		if updatePrefs {
			st.SetScopePresetPrefs(scope, prefs)
		}
		res, pErr := writer.ApplyPresets(config.PresetSyncOptions{
			TargetOS:     r.targetOS(),
			Locale:       i18n.Current(),
			WorkspaceDir: strings.TrimSpace(workspaceDir),
			Prefs:        st.ScopePresetPrefs(scope),
			Managed:      st.ScopeManagedPresets(scope),
		})
		if pErr != nil {
			return pErr
		}
		out = res
		prevManaged := st.ScopeManagedPresets(scope)
		if res != nil {
			st.SetScopeManagedPresets(scope, res.ManagedPresets)
		}
		wroteFiles := res != nil && len(res.WrittenPaths) > 0
		if wroteFiles && res.BackupDir != "" {
			recordTargetBackupMeta(st, adapter, deps, res.BackupDir)
		}
		if updatePrefs || wroteFiles || !slices.Equal(prevManaged, st.ScopeManagedPresets(scope)) {
			if saveErr := state.Save(r.AppHome, st); saveErr != nil {
				return saveErr
			}
		}
		return nil
	})
	return out, err
}

func (r *Runner) runRestoreInternal(adapter agent.Adapter, opts ConfigureOptions) (bool, error) {
	meta := adapter.Meta()
	writer, err := adapter.Config(r.offlineDeps(adapter))
	if err != nil {
		return false, err
	}
	if !opts.Yes {
		ok, err := r.UI.Confirm(i18n.Tf("确认将 %s 配置还原到首次写入前的备份？(y/N): ", "Restore %s configuration to its initial backup? (y/N): ", meta.DisplayName))
		if err != nil {
			return false, err
		}
		if !ok {
			r.UI.Info(i18n.T("已取消还原。", "Restore canceled."))
			return true, nil
		}
	}
	if err := writer.Restore(config.RestoreOptions{Force: opts.Force}); err != nil {
		return false, err
	}
	_ = profile.Delete(r.AppHome, agent.AuthScope(adapter))
	st, stErr := r.loadOrRecoverState()
	if stErr != nil {
		return false, fmt.Errorf(i18n.T("配置已还原，但读取托管状态文件失败：%w", "config restored, but failed to load state file: %w"), stErr)
	}
	changed := false
	scope := agent.AuthScope(adapter)
	if len(st.ScopeManagedPresets(scope)) > 0 {
		st.SetScopeManagedPresets(scope, nil)
		changed = true
	}
	if clearScopeBackupDirs(st, scope, "") {
		changed = true
	}
	if changed {
		if saveErr := state.Save(r.AppHome, st); saveErr != nil {
			return false, fmt.Errorf(i18n.T("配置已还原，但更新托管状态文件失败：%w", "config restored, but failed to update state file: %w"), saveErr)
		}
	}
	r.UI.OK(i18n.Tf("%s 配置已成功还原至备份版本。", "%s configuration restored from backup.", meta.DisplayName))
	return false, nil
}

// AgentBackupDir locates the backup directory for adapter from its writer or state.
func (r *Runner) AgentBackupDir(a agent.Adapter, st *state.State) string {
	if a == nil {
		return ""
	}
	deps := r.offlineDeps(a)
	if w, err := a.Config(deps); err == nil && w != nil {
		if dir := strings.TrimSpace(w.BackupDir()); dir != "" {
			return dir
		}
	}
	if st != nil {
		if tg := st.Targets[a.Meta().ID]; tg != nil && strings.TrimSpace(tg.BackupDir) != "" {
			return strings.TrimSpace(tg.BackupDir)
		}
		scope := agent.AuthScope(a)
		for _, tg := range st.Targets {
			if tg != nil && strings.EqualFold(tg.AuthScope, scope) && strings.TrimSpace(tg.BackupDir) != "" {
				return strings.TrimSpace(tg.BackupDir)
			}
		}
	}
	return ""
}

// HasBackupOnDisk reports whether adapter has a manifest-backed backup directory on disk.
func (r *Runner) HasBackupOnDisk(a agent.Adapter, st *state.State) (string, bool) {
	if bdir := r.AgentBackupDir(a, st); bdir != "" {
		if _, err := os.Stat(filepath.Join(bdir, config.ManifestFile)); err == nil {
			return bdir, true
		}
	}
	return "", false
}

// ConfigPaths returns the read-only target config paths (or config home directory) for adapter.
func (r *Runner) ConfigPaths(a agent.Adapter) []string {
	if a == nil {
		return nil
	}
	deps := r.offlineDeps(a)
	if w, err := a.Config(deps); err == nil && w != nil {
		if paths := w.TargetPaths(); len(paths) > 0 {
			return paths
		}
	}
	if home, err := a.ConfigHome(deps); err == nil && home != "" {
		return []string{home}
	}
	return nil
}

// HasAPIKey reports whether adapter has a valid BaseURL + APIKey configured on disk.
func (r *Runner) HasAPIKey(a agent.Adapter) bool {
	if a == nil {
		return false
	}
	deps := r.offlineDeps(a)
	w, err := a.Config(deps)
	if err != nil || w == nil {
		return false
	}
	cfg, err := w.ReadCurrent()
	return err == nil && cfg != nil && strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != ""
}

// HasAnyAuth reports whether adapter is configured with either an API Key or an official OAuth session.
func (r *Runner) HasAnyAuth(a agent.Adapter) bool {
	if a == nil {
		return false
	}
	if st, ok := r.InspectAuth(a); ok {
		return st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth
	}
	return r.HasAPIKey(a)
}

// BackupRestorePlan holds pre-validated backup targets ready for atomic restore.
type BackupRestorePlan struct {
	adapters []agent.Adapter
	targets  []backupRestoreTarget
}

type backupRestoreTarget struct {
	adapter agent.Adapter
	writer  config.Writer
}

// ValidateBackups performs a strictly read-only precheck of all manifest.json, .bak files,
// and path containment fences across adapters, collecting a restore plan with zero disk writes.
func (r *Runner) ValidateBackups(adapters []agent.Adapter, st *state.State, opts config.RestoreOptions) (*BackupRestorePlan, error) {
	opts.ValidateOnly = true
	plan := &BackupRestorePlan{adapters: adapters}
	seenBackupDir := map[string]struct{}{}
	for _, a := range adapters {
		deps := r.offlineDeps(a)
		w, wErr := a.Config(deps)
		if wErr != nil {
			return nil, fmt.Errorf(i18n.T("初始化 %s 配置还原器失败：%w", "failed to initialize config restorer for %s: %w"), a.Meta().DisplayName, wErr)
		}
		if w == nil {
			return nil, fmt.Errorf(i18n.T("初始化 %s 配置还原器失败：返回空 Writer", "failed to initialize config restorer for %s: nil writer"), a.Meta().DisplayName)
		}
		bdir := strings.TrimSpace(w.BackupDir())
		if bdir == "" {
			bdir = r.AgentBackupDir(a, st)
		}
		if bdir == "" {
			return nil, fmt.Errorf(i18n.T("无法定位 %s 的配置备份目录", "cannot locate config backup directory for %s"), a.Meta().DisplayName)
		}
		key := fsutil.NormalizePath(bdir)
		if _, dup := seenBackupDir[key]; dup {
			continue
		}
		manifestPath := filepath.Join(bdir, config.ManifestFile)
		if _, statErr := os.Stat(manifestPath); statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf(i18n.T("读取 %s 配置备份清单失败：%w", "failed to read config backup manifest for %s: %w"), a.Meta().DisplayName, statErr)
		}
		if err := w.Restore(opts); err != nil {
			return nil, err
		}
		seenBackupDir[key] = struct{}{}
		plan.targets = append(plan.targets, backupRestoreTarget{adapter: a, writer: w})
	}
	return plan, nil
}

// RestoreBackups executes the disk writes for a pre-validated BackupRestorePlan.
func (r *Runner) RestoreBackups(plan *BackupRestorePlan, st *state.State, restoreOpts config.RestoreOptions) error {
	return r.restoreBackupsInternal(plan, st, restoreOpts, false)
}

func (r *Runner) restoreBackupsInternal(plan *BackupRestorePlan, st *state.State, restoreOpts config.RestoreOptions, deleteProfiles bool) error {
	if plan == nil {
		return nil
	}
	stateChanged := false
	for _, item := range plan.targets {
		if err := item.writer.Restore(restoreOpts); err != nil {
			return err
		}
		if st != nil {
			scope := agent.AuthScope(item.adapter)
			if len(st.ScopeManagedPresets(scope)) > 0 {
				st.SetScopeManagedPresets(scope, nil)
				stateChanged = true
			}
			if clearScopeBackupDirs(st, scope, "") {
				stateChanged = true
			}
		}
		r.UI.OK(i18n.Tf("已还原 %s 配置文件至安装前状态。", "Restored %s config files to their pre-install state.", item.adapter.Meta().DisplayName))
	}
	if st != nil && stateChanged && deleteProfiles && strings.TrimSpace(r.AppHome) != "" {
		if saveErr := state.Save(r.AppHome, st); saveErr != nil {
			return saveErr
		}
	}
	if deleteProfiles {
		for _, a := range plan.adapters {
			_ = profile.Delete(r.AppHome, agent.AuthScope(a))
		}
	}
	return nil
}
