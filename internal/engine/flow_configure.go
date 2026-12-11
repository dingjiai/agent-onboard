package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DirectConfigureOptions supplies explicit connection values from trusted local
// interactive surfaces (such as the loopback GUI) without CLI secret flags.
type DirectConfigureOptions struct {
	Agent             string `json:"agent"`
	BaseURL           string `json:"base_url"`
	APIKey            string `json:"api_key"`
	Model             string `json:"model"`
	AuthMode          string `json:"auth_mode,omitempty"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http,omitempty"`
}

// TestConfigResult summarizes a two-phase pure in-memory connectivity & live chat probe
// performed by TestConfigDirect without touching any local config files or backups.
// When Phase A (gateway + auth + model list) succeeds and Phase B (live chat) fails
// (e.g. zero balance / HTTP 402 / quota exceeded), TestConfigDirect returns (*TestConfigResult, nil)
// with GatewayOK=true, ChatOK=false, and structured failure metadata preserved.
type TestConfigResult struct {
	AgentID        string   `json:"agent_id"`
	GatewayOK      bool     `json:"gateway_ok"`
	ChatOK         bool     `json:"chat_ok"`
	BaseURL        string   `json:"base_url"`
	URLCorrected   bool     `json:"url_corrected,omitempty"`
	AuthMode       string   `json:"auth_mode,omitempty"`
	Models         []string `json:"models,omitempty"`
	ModelCount     int      `json:"model_count"`
	TestedModel    string   `json:"tested_model"`
	ReplyText      string   `json:"reply_text,omitempty"`
	LatencyMs      int64    `json:"latency_ms"`
	ChatStatusCode int      `json:"chat_status_code,omitempty"`
	QuotaLikely    bool     `json:"quota_likely,omitempty"`
	ChatError      string   `json:"chat_error,omitempty"`
}

const maxDiagnosticModels = 30

func (e *Engine) loadReusableProfile(adapter agent.Adapter, w config.Writer) (*config.CurrentConfig, bool) {
	if live := e.readLiveProfileFromWriter(w); live != nil {
		return live, strings.HasPrefix(strings.ToLower(strings.TrimSpace(live.BaseURL)), "http://")
	}
	if adapter != nil {
		if prof, err := profile.Load(e.AppHome, authScopeForAdapter(adapter)); err == nil && prof != nil {
			return &config.CurrentConfig{
				BaseURL:  prof.BaseURL,
				APIKey:   prof.APIKey,
				Model:    prof.Model,
				AuthMode: prof.AuthMode,
			}, prof.AllowInsecureHTTP
		}
	}
	return nil, false
}

func sameBaseURLVerbatim(a, b string) bool {
	na := strings.TrimRight(strings.TrimSpace(a), "/")
	nb := strings.TrimRight(strings.TrimSpace(b), "/")
	return na != "" && strings.EqualFold(na, nb)
}

func resolveEffectiveAuthMode(protocol provider.Protocol, explicit string, saved *config.CurrentConfig) config.AuthMode {
	if protocol != provider.ProtocolAnthropicMessages {
		return config.AuthModeDefault
	}
	switch config.AuthMode(strings.ToLower(strings.TrimSpace(explicit))) {
	case config.AuthModeBearer:
		return config.AuthModeBearer
	case config.AuthModeXAPIKey:
		return config.AuthModeXAPIKey
	}
	if saved != nil && saved.AuthMode != "" {
		return saved.AuthMode
	}
	return config.AuthModeXAPIKey
}

// ConfigureDirect writes agent configuration strictly offline and verbatim
// (zero HTTP requests, zero URL rewriting, zero plaintext HTTP blocking).
func (e *Engine) ConfigureDirect(_ context.Context, req DirectConfigureOptions) (*config.WriteResult, error) {
	var res *config.WriteResult
	err := e.withInstanceLock(func() error {
		adapter, err := e.resolveTargetAgent(req.Agent, true)
		if err != nil {
			return err
		}
		targetOS := e.resolvedTargetOS(nil)
		deps := e.agentRuntimeDeps(adapter, nil, nil, targetOS, nil)
		writer, err := adapter.Config(deps)
		if err != nil {
			return err
		}

		savedCfg, _ := e.loadReusableProfile(adapter, writer)
		baseURL := strings.TrimSpace(req.BaseURL)
		apiKey := strings.TrimSpace(req.APIKey)
		model := strings.TrimSpace(req.Model)
		if apiKey != "" && e.UI != nil {
			e.UI.RegisterSecret(apiKey)
		}

		if baseURL == "" && savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" {
			baseURL = strings.TrimSpace(savedCfg.BaseURL)
		}
		if apiKey == "" && savedCfg != nil && strings.TrimSpace(savedCfg.APIKey) != "" {
			if !sameBaseURLVerbatim(savedCfg.BaseURL, baseURL) {
				return &ui.UserError{
					Title: i18n.T("更换接口地址时请重新输入对应的 API Key", "Re-enter API Key when changing Base URL"),
					Cause: i18n.T("出于安全保护，修改 Base URL 指向新地址时不会自动复用原有 API Key。", "For security, the saved API Key is not reused automatically when switching to a different Base URL."),
					Fix:   []string{i18n.T("请填写新接口地址对应的 API Key 后再保存。", "Enter the API Key for the new Base URL before saving.")},
				}
			}
			apiKey = strings.TrimSpace(savedCfg.APIKey)
			if e.UI != nil {
				e.UI.RegisterSecret(apiKey)
			}
		}

		authMode := resolveEffectiveAuthMode(adapter.Meta().Protocol, req.AuthMode, savedCfg)
		res, err = e.commitOfflineConfiguration(adapter, deps, writer, config.WriteOptions{
			BaseURL:         baseURL,
			APIKey:          apiKey,
			Model:           model,
			TargetOS:        targetOS,
			AuthMode:        authMode,
			AllowEmptyModel: true,
		})
		return err
	})
	return res, err
}

// RunConfigure performs strictly offline, verbatim local configuration (or backup restore)
// with zero HTTP requests, zero URL rewriting, and zero plaintext HTTP blocking.
func (e *Engine) RunConfigure(_ context.Context, opts ConfigureOptions) error {
	return e.withInstanceLock(func() error {
		adapter, err := e.resolveTargetAgent(opts.Agent, true)
		if err != nil {
			return err
		}
		if opts.Restore {
			_, err := e.runRestoreInternal(adapter, opts)
			return err
		}

		meta := adapter.Meta()
		targetOS := e.resolvedTargetOS(nil)
		deps := e.agentRuntimeDeps(adapter, nil, nil, targetOS, nil)
		writer, err := adapter.Config(deps)
		if err != nil {
			return err
		}

		for _, envVar := range meta.ConflictEnvVars {
			if trimmed := strings.TrimSpace(envVar); trimmed != "" && strings.TrimSpace(os.Getenv(trimmed)) != "" {
				e.UI.Warn(i18n.Tf(
					"检测到当前终端环境中已设置 %s，可能与即将写入的 %s 配置凭证冲突；如连接异常请取消该环境变量后重开终端。",
					"Environment variable %s is set and may conflict with %s config credentials; unset it and reopen your terminal if auth fails.",
					trimmed, meta.DisplayName,
				))
			}
		}

		e.UI.Info(i18n.Tf(
			"说明：API Key 只会离线原样写入你本机的 %s 配置目录，不发起任何网络请求，绝不上传。",
			"Note: Your API Key is saved offline verbatim to your local %s config directory with zero network requests.",
			meta.DisplayName,
		))

		savedCfg, _ := e.loadReusableProfile(adapter, writer)

		baseURL := strings.TrimSpace(opts.BaseURL)
		if baseURL == "" {
			baseURL = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_BASE_URL"))
		}
		if baseURL == "" {
			if !e.UI.IsTTY() || opts.Yes {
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
				raw, pErr := e.UI.PromptLine(basePrompt)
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
			e.UI.RegisterSecret(apiKey)
		}
		canReuseSaved := savedCfg != nil && strings.TrimSpace(savedCfg.APIKey) != ""
		sameBase := canReuseSaved && sameBaseURLVerbatim(savedCfg.BaseURL, baseURL)

		if apiKey == "" {
			if sameBase && (opts.Yes || !e.UI.IsTTY()) {
				apiKey = strings.TrimSpace(savedCfg.APIKey)
				e.UI.RegisterSecret(apiKey)
				e.UI.Info(i18n.T("未提供新 API Key，已沿用本机已保存的密钥（接口地址未变化）。", "No new API Key provided; reusing saved key for unchanged Base URL."))
			} else if canReuseSaved && !sameBase && (opts.Yes || !e.UI.IsTTY()) {
				return &ui.UserError{
					Title: i18n.T("已更换接口地址，请重新输入 API Key", "Base URL changed; please enter API Key"),
					Cause: i18n.T("为防止本机旧密钥被自动发送到新的接口地址，更换 BaseURL 时禁止留空复用旧密钥。", "To prevent leaking an existing key to a new endpoint, reusing a saved key across different Base URLs is disallowed."),
					Fix:   []string{i18n.T("请通过环境变量 AGENT_ONBOARD_API_KEY 传入新接口地址对应的 API Key 后重试。", "Provide the API Key for the new Base URL via AGENT_ONBOARD_API_KEY and retry.")},
				}
			} else if !e.UI.IsTTY() {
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
				rawKey, pErr := e.UI.PromptSecret(keyPrompt)
				if pErr != nil {
					return pErr
				}
				apiKey = strings.TrimSpace(rawKey)
				if apiKey == "" && sameBase {
					apiKey = strings.TrimSpace(savedCfg.APIKey)
					e.UI.Info(i18n.T("未输入新 API Key，已沿用本机已保存的密钥（接口地址未变化）。", "No new API Key entered; reusing saved key for unchanged Base URL."))
				} else if apiKey == "" && canReuseSaved && !sameBase {
					return &ui.UserError{
						Title: i18n.T("已更换接口地址，请重新输入 API Key", "Base URL changed; please enter API Key"),
						Cause: i18n.T("更换 BaseURL 时禁止留空复用旧密钥。", "Reusing a saved key across different Base URLs is disallowed."),
						Fix:   []string{i18n.T("请输入新接口地址对应的 API Key 后重试。", "Enter the API Key for the new Base URL and retry.")},
					}
				}
				if apiKey != "" {
					e.UI.RegisterSecret(apiKey)
				}
			}
		}

		model := strings.TrimSpace(opts.Model)
		if model == "" && e.UI.IsTTY() && !opts.Yes {
			curModel := ""
			if savedCfg != nil {
				curModel = strings.TrimSpace(savedCfg.Model)
			}
			modelPrompt := i18n.T("请输入默认模型 ID（可留空直接回车）：", "Enter default model ID (optional, press Enter to skip): ")
			if curModel != "" {
				modelPrompt = i18n.Tf("请输入默认模型 ID（直接回车沿用 %s）：", "Enter default model ID (press Enter to keep %s): ", curModel)
			}
			rawModel, pErr := e.UI.PromptLine(modelPrompt)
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

		authMode := resolveEffectiveAuthMode(meta.Protocol, opts.AuthMode, savedCfg)

		previews, pErr := writer.PreviewDefaults(targetOS)
		if pErr != nil {
			return pErr
		}
		e.UI.Printf(i18n.T("\n即将离线原样写入以下 %s 配置（写前自动备份原配置）：\n", "\nWriting %s configuration offline verbatim (existing files backed up automatically):\n"), meta.DisplayName)
		e.UI.Printf(i18n.T("  • 目标文件：%s\n", "  • Target files: %s\n"), strings.Join(writer.TargetPaths(), ", "))
		e.UI.Printf(i18n.T("  • 接口地址：%s\n", "  • Base URL: %s\n"), baseURL)
		e.UI.Printf(i18n.T("  • API Key ：%s\n", "  • API Key: %s\n"), ui.MaskSecret(apiKey))
		if meta.Protocol == provider.ProtocolAnthropicMessages {
			if authMode == config.AuthModeBearer {
				e.UI.Println(i18n.T("  • 鉴权方式：ANTHROPIC_AUTH_TOKEN（Bearer）", "  • Auth mode: ANTHROPIC_AUTH_TOKEN (Bearer)"))
			} else {
				e.UI.Println(i18n.T("  • 鉴权方式：ANTHROPIC_API_KEY（x-api-key）", "  • Auth mode: ANTHROPIC_API_KEY (x-api-key)"))
			}
		}
		if model != "" {
			e.UI.Printf(i18n.T("  • 默认模型：%s\n", "  • Default model: %s\n"), model)
		}
		for _, p := range previews {
			if label := strings.TrimSpace(p.Label); label != "" {
				e.UI.Printf(i18n.T("  • 开箱优化：%s\n", "  • Default preset: %s\n"), label)
			}
		}

		if !opts.Yes {
			ok, cErr := e.UI.Confirm(i18n.T("\n确认写入配置？输入 y 继续，其他键取消：", "\nWrite configuration? Enter y to continue, anything else to cancel: "))
			if cErr != nil {
				return cErr
			}
			if !ok {
				e.UI.Info(i18n.T("已取消写入，未对本机配置做任何修改。", "Canceled; no local config files were modified."))
				return nil
			}
		}

		_, err = e.commitOfflineConfiguration(adapter, deps, writer, config.WriteOptions{
			BaseURL:         baseURL,
			APIKey:          apiKey,
			Model:           model,
			TargetOS:        targetOS,
			AuthMode:        authMode,
			AllowEmptyModel: true,
		})
		return err
	})
}

func (e *Engine) commitOfflineConfiguration(
	adapter agent.Adapter,
	deps agent.RuntimeDeps,
	writer config.Writer,
	writeOpts config.WriteOptions,
) (*config.WriteResult, error) {
	meta := adapter.Meta()
	writeRes, err := writer.Write(writeOpts)
	if err != nil {
		return nil, err
	}
	_ = profile.Save(e.AppHome, profile.SavedProfile{
		AgentID:           authScopeForAdapter(adapter),
		BaseURL:           strings.TrimSpace(writeOpts.BaseURL),
		APIKey:            strings.TrimSpace(writeOpts.APIKey),
		Model:             strings.TrimSpace(writeOpts.Model),
		AuthMode:          writeOpts.AuthMode,
		AllowInsecureHTTP: strings.HasPrefix(strings.ToLower(strings.TrimSpace(writeOpts.BaseURL)), "http://"),
	})
	writeRes.BaseURL = strings.TrimSpace(writeOpts.BaseURL)
	for _, w := range writeRes.Warnings {
		if trimmed := strings.TrimSpace(w); trimmed != "" {
			e.UI.Warn(trimmed)
		}
	}

	st, stErr := e.loadOrRecoverState()
	if stErr != nil {
		return nil, fmt.Errorf(i18n.T("配置已写入，但加载托管状态文件失败：%w", "config written, but failed to load state file: %w"), stErr)
	}
	tg := st.EnsureTarget(meta.ID)
	if tg.AuthScope == "" {
		tg.AuthScope = authScopeForAdapter(adapter)
	}
	if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
		tg.ConfigHome = cfgHome
	}
	if writeRes.BackupDir != "" {
		tg.BackupDir = writeRes.BackupDir
	}
	st.MarkTargetStep(meta.ID, "configure")
	st.MarkStep("configure")
	if saveErr := state.Save(e.AppHome, st); saveErr != nil {
		return nil, fmt.Errorf(i18n.T("配置已写入，但保存托管状态文件失败：%w", "config written, but failed to save state file: %w"), saveErr)
	}

	e.UI.OK(i18n.T("配置已离线保存！备份保存在：", "Configuration saved offline! Backup stored at: ") + writeRes.BackupDir)
	return writeRes, nil
}

func (e *Engine) runRestoreInternal(adapter agent.Adapter, opts ConfigureOptions) (bool, error) {
	meta := adapter.Meta()
	deps := e.agentRuntimeDeps(adapter, nil, nil, e.resolvedTargetOS(nil), nil)
	writer, err := adapter.Config(deps)
	if err != nil {
		return false, err
	}
	if !opts.Yes {
		ok, err := e.UI.Confirm(i18n.Tf("确认将 %s 配置还原到首次写入前的备份？(y/N): ", "Restore %s configuration to its initial backup? (y/N): ", meta.DisplayName))
		if err != nil {
			return false, err
		}
		if !ok {
			e.UI.Info(i18n.T("已取消还原。", "Restore canceled."))
			return true, nil
		}
	}
	if err := writer.Restore(config.RestoreOptions{Force: opts.Force}); err != nil {
		return false, err
	}
	_ = profile.Delete(e.AppHome, authScopeForAdapter(adapter))
	st, stErr := e.loadOrRecoverState()
	if stErr != nil {
		return false, fmt.Errorf(i18n.T("配置已还原，但读取托管状态文件失败：%w", "config restored, but failed to load state file: %w"), stErr)
	}
	changed := false
	if tg := st.Targets[meta.ID]; tg != nil {
		if tg.BackupDir != "" {
			tg.BackupDir = ""
			changed = true
		}
		if !tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) == "" && len(tg.PathEntries) == 0 {
			delete(st.Targets, meta.ID)
			changed = true
		}
	}
	if changed {
		if saveErr := state.Save(e.AppHome, st); saveErr != nil {
			return false, fmt.Errorf(i18n.T("配置已还原，但更新托管状态文件失败：%w", "config restored, but failed to update state file: %w"), saveErr)
		}
	}
	e.UI.OK(i18n.Tf("%s 配置已成功还原至备份版本。", "%s configuration restored from backup.", meta.DisplayName))
	return false, nil
}

func normalizeBaseURLForProtocol(protocol provider.Protocol, raw string) (string, error) {
	if protocol == provider.ProtocolAnthropicMessages {
		return provider.NormalizeAnthropicBaseURL(raw)
	}
	return provider.NormalizeBaseURL(raw)
}

// TestConfigDirect performs a unified two-phase pure in-memory connectivity & live chat probe
// without writing any local configuration files or backups:
//   - Phase A: URL sanitization & /v1 auto-completion, dual-auth (x-api-key/Bearer) & model list probe.
//   - Phase B: minimal live chat probe ("请只回复：你好"). If Phase A passes and Phase B fails,
//     returns (*TestConfigResult{GatewayOK: true, ChatOK: false, ...}, nil) with full Phase A data.
func (e *Engine) TestConfigDirect(ctx context.Context, req DirectConfigureOptions) (*TestConfigResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	adapter, err := e.resolveTargetAgent(req.Agent, true)
	if err != nil {
		return nil, err
	}
	meta := adapter.Meta()
	targetOS := e.resolvedTargetOS(nil)

	if e.UI != nil {
		e.UI.Info(i18n.T("正在执行纯内存连通性检测（不修改本地配置文件）...", "Running in-memory connectivity test (no local config files modified)..."))
	}

	rawBase := strings.TrimSpace(req.BaseURL)
	rawKey := strings.TrimSpace(req.APIKey)
	requestedModel := strings.TrimSpace(req.Model)
	authHint := strings.TrimSpace(req.AuthMode)
	allowInsecure := req.AllowInsecureHTTP

	if rawKey == "" {
		deps := e.agentRuntimeDeps(adapter, nil, nil, targetOS, nil)
		w, wErr := adapter.Config(deps)
		if wErr != nil {
			if rawBase == "" {
				return nil, wErr
			}
		} else if w != nil {
			cur, savedAllowInsecure := e.loadReusableProfile(adapter, w)
			if cur == nil {
				if rawBase == "" {
					if _, rErr := w.ReadCurrent(); rErr != nil {
						return nil, rErr
					}
				}
			} else if strings.TrimSpace(cur.APIKey) != "" {
				savedBase := strings.TrimSpace(cur.BaseURL)
				if rawBase == "" {
					rawBase = savedBase
					rawKey = strings.TrimSpace(cur.APIKey)
				} else {
					curNorm, curErr := normalizeBaseURLForProtocol(meta.Protocol, savedBase)
					newNorm, newErr := normalizeBaseURLForProtocol(meta.Protocol, rawBase)
					if newErr != nil {
						return nil, newErr
					}
					if curErr != nil || curNorm == "" || !strings.EqualFold(newNorm, curNorm) {
						return nil, &ui.UserError{
							Title: i18n.T("更换接口地址时请重新输入对应的 API Key", "Re-enter API Key when changing Base URL"),
							Cause: i18n.T("出于安全保护，修改 Base URL 指向新地址时不会自动复用原有 API Key。", "For security, the saved API Key is not reused automatically when switching to a different Base URL."),
							Fix:   []string{i18n.T("请填写新接口地址对应的 API Key 后再检测。", "Enter the API Key for the new Base URL before testing.")},
						}
					}
					rawKey = strings.TrimSpace(cur.APIKey)
				}
				if requestedModel == "" && strings.TrimSpace(cur.Model) != "" {
					requestedModel = strings.TrimSpace(cur.Model)
				}
				if authHint == "" && cur.AuthMode != "" {
					authHint = string(cur.AuthMode)
				}
				if savedAllowInsecure {
					allowInsecure = true
				}
			}
		}
	}

	if rawKey != "" && e.UI != nil {
		e.UI.RegisterSecret(rawKey)
	}

	normBase, bErr := normalizeBaseURLForProtocol(meta.Protocol, rawBase)
	if bErr != nil {
		return nil, bErr
	}
	switch provider.ClassifyBaseURLTransport(normBase) {
	case provider.TransportPrivateHTTP:
		if e.UI != nil {
			e.UI.Info(i18n.Tf(
				"[提示] 当前接口地址（%s）使用局域网/内网明文 HTTP（未加密），请确认处于可信内网环境。",
				"[Note] Endpoint %s uses unencrypted LAN/private HTTP; make sure you trust this network.",
				normBase,
			))
		}
	case provider.TransportPublicPlaintextHTTP:
		if !allowInsecure {
			return nil, &ui.UserError{
				Code:  "insecure_http_required",
				Title: i18n.T("安全红线：已拒绝通过公网明文 HTTP 传输 API Key", "Security Block: Refused plaintext HTTP over public network"),
				Cause: i18n.Tf("接口地址 %q 使用未加密的公网 http:// 协议，直接请求会导致 API Key 在公网明文暴露。", "Endpoint %q uses unencrypted public http://, which would expose your API Key in plaintext.", normBase),
				Fix: []string{
					i18n.T("请将接口地址改为 https:// 加密地址（推荐）。", "Switch the Base URL to https:// (recommended)."),
					i18n.T("若确需在受控测试环境检测公网明文 HTTP 接口，请传入 --allow-insecure-http。", "If plaintext HTTP is strictly required in a controlled test environment, pass --allow-insecure-http."),
				},
			}
		}
	}

	apiKey, kErr := provider.NormalizeKey(rawKey)
	if kErr != nil {
		return nil, kErr
	}
	if e.UI != nil {
		e.UI.RegisterSecret(apiKey)
	}

	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	probeClient := e.httpClientFor(15*time.Second, proxyCfg)
	fallbackModel, _ := adapter.SelectModel(nil)

	probeRes, pErr := provider.ProbeModelsWithOptions(ctx, probeClient, provider.ProbeModelsOptions{
		Protocol:       meta.Protocol,
		BaseURL:        rawBase,
		APIKey:         apiKey,
		RequestedModel: requestedModel,
		AuthModeHint:   authHint,
		SelectModel: func(models []string) string {
			picked, isFallback := adapter.SelectModel(models)
			if isFallback {
				return ""
			}
			return picked
		},
		FallbackModel: fallbackModel,
		ProxyConfig:   &proxyCfg,
	})
	if pErr != nil {
		return nil, pErr
	}

	selectedModel := requestedModel
	if selectedModel == "" {
		selectedModel = probeRes.SelectedModel
	}
	tempCfg := &config.CurrentConfig{
		BaseURL:  probeRes.ResolvedBaseURL,
		APIKey:   apiKey,
		Model:    selectedModel,
		AuthMode: config.AuthMode(probeRes.AuthMode),
	}

	rankedModels, modelCount := rankAndCapModels(adapter, probeRes.Models, maxDiagnosticModels)
	verifyClient := e.httpClientFor(30*time.Second, proxyCfg)
	verifyDeps := e.agentRuntimeDeps(adapter, verifyClient, proxyConfigPtr(proxyCfg), targetOS, nil)

	if e.UI != nil {
		e.UI.Info(i18n.Tf(
			"即将对 %s（模型：%s）发送一次极小额真实对话检测（不修改本地配置）...",
			"Sending a minimal live chat probe to %s (model: %s, no local config modified)...",
			tempCfg.BaseURL, tempCfg.Model,
		))
	}
	stageBStart := time.Now()
	res, err := adapter.Verify(ctx, verifyDeps, tempCfg)
	if err != nil {
		latencyMs := time.Since(stageBStart).Milliseconds()
		var apiErr *provider.APIError
		if errors.As(err, &apiErr) && apiErr != nil && apiErr.AuthMode != "" {
			tempCfg.AuthMode = config.AuthMode(apiErr.AuthMode)
		}
		statusCode, chatErrMsg, quotaLikely := classifyStageBError(err, e.secretList())
		if e.UI != nil {
			if statusCode > 0 {
				e.UI.Warn(i18n.Tf(
					"接口与密钥连通正常，但大模型对话返回 HTTP %d：%s",
					"Endpoint & API key OK, but live chat returned HTTP %d: %s",
					statusCode, chatErrMsg,
				))
			} else {
				e.UI.Warn(i18n.Tf(
					"接口与密钥连通正常，但大模型对话检测失败：%s",
					"Endpoint & API key OK, but live chat probe failed: %s",
					chatErrMsg,
				))
			}
		}
		return &TestConfigResult{
			AgentID:        meta.ID,
			GatewayOK:      true,
			ChatOK:         false,
			BaseURL:        tempCfg.BaseURL,
			URLCorrected:   probeRes.URLCorrected,
			AuthMode:       string(tempCfg.AuthMode),
			Models:         rankedModels,
			ModelCount:     modelCount,
			TestedModel:    tempCfg.Model,
			LatencyMs:      latencyMs,
			ChatStatusCode: statusCode,
			QuotaLikely:    quotaLikely,
			ChatError:      chatErrMsg,
		}, nil
	}
	if res != nil && res.AuthMode != "" {
		tempCfg.AuthMode = res.AuthMode
	}
	if e.UI != nil {
		e.UI.OK(i18n.Tf("纯内存连通性检测通过！（耗时 %dms）", "In-memory connectivity test passed! (%dms)", res.Latency.Milliseconds()))
		e.UI.Printf(i18n.T("  模型回复：%s\n", "  Model reply: %s\n"), res.ReplyText)
	}
	return &TestConfigResult{
		AgentID:      meta.ID,
		GatewayOK:    true,
		ChatOK:       true,
		BaseURL:      tempCfg.BaseURL,
		URLCorrected: probeRes.URLCorrected,
		AuthMode:     string(tempCfg.AuthMode),
		Models:       rankedModels,
		ModelCount:   modelCount,
		TestedModel:  tempCfg.Model,
		ReplyText:    res.ReplyText,
		LatencyMs:    res.Latency.Milliseconds(),
	}, nil
}

func (e *Engine) secretList() []string {
	if e == nil || e.UI == nil {
		return nil
	}
	return e.UI.Secrets()
}

func rankAndCapModels(adapter agent.Adapter, raw []string, limit int) (models []string, total int) {
	if len(raw) == 0 {
		return nil, 0
	}
	dedup := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, m := range raw {
		id := strings.TrimSpace(m)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		dedup = append(dedup, id)
	}
	total = len(dedup)
	if total == 0 {
		return nil, 0
	}

	var ordered []string
	if ranker, ok := adapter.(agent.ModelRanker); ok && ranker != nil {
		ordered = ranker.RankModels(dedup)
	}
	if len(ordered) == 0 {
		ordered = dedup
	}
	if limit > 0 && len(ordered) > limit {
		ordered = ordered[:limit]
	}
	return ordered, total
}

func classifyStageBError(err error, secrets []string) (statusCode int, summary string, quotaLikely bool) {
	var apiErr *provider.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		statusCode = apiErr.StatusCode
		upstream := strings.TrimSpace(apiErr.UpstreamMessage)
		quotaLikely = provider.IsQuotaLikelyError(statusCode, upstream)
		switch {
		case upstream != "":
			summary = upstream
		case apiErr.UserErr != nil && strings.TrimSpace(apiErr.UserErr.Cause) != "":
			summary = strings.TrimSpace(apiErr.UserErr.Cause)
		case apiErr.UserErr != nil && strings.TrimSpace(apiErr.UserErr.Title) != "":
			summary = strings.TrimSpace(apiErr.UserErr.Title)
		default:
			summary = err.Error()
		}
		return statusCode, ui.ScrubLogText(summary, secrets...), quotaLikely
	}
	var ue *ui.UserError
	if errors.As(err, &ue) && ue != nil {
		msg := strings.TrimSpace(ue.Cause)
		if msg == "" {
			msg = strings.TrimSpace(ue.Title)
		}
		scrubbed := ui.ScrubLogText(msg, secrets...)
		return 0, scrubbed, provider.IsQuotaLikelyError(0, scrubbed)
	}
	scrubbed := ui.ScrubLogText(strings.TrimSpace(err.Error()), secrets...)
	return 0, scrubbed, provider.IsQuotaLikelyError(0, scrubbed)
}
