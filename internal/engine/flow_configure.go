package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type preparedConfig struct {
	deps              agent.RuntimeDeps
	writer            config.Writer
	writeOpts         config.WriteOptions
	urlCorrected      bool
	allowInsecureHTTP bool
	models            []string
}

// DirectConfigureOptions supplies explicit connection values from trusted local
// interactive surfaces (such as the loopback GUI) without CLI secret flags.
type DirectConfigureOptions struct {
	Agent             string `json:"agent"`
	BaseURL           string `json:"base_url"`
	APIKey            string `json:"api_key"`
	Model             string `json:"model"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http"`
}

// PreparedDirectConfig holds a validated, ready-to-commit configuration produced by PrepareConfigureDirect.
type PreparedDirectConfig struct {
	adapter agent.Adapter
	prep    *preparedConfig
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

func (e *Engine) prepareConfigureDirectInternal(ctx context.Context, req DirectConfigureOptions, dryRun bool) (*PreparedDirectConfig, error) {
	adapter, err := e.resolveTargetAgent(req.Agent, true)
	if err != nil {
		return nil, err
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	apiKey := strings.TrimSpace(req.APIKey)
	model := strings.TrimSpace(req.Model)
	authHint := ""
	reusingSaved := false

	if apiKey == "" {
		deps := e.agentRuntimeDeps(adapter, nil, nil, e.resolvedTargetOS(nil), nil)
		w, wErr := adapter.Config(deps)
		if wErr != nil {
			if baseURL == "" {
				return nil, wErr
			}
		} else if w != nil {
			cur, savedAllowInsecure := e.loadReusableProfile(adapter, w)
			if cur == nil {
				if baseURL == "" {
					if _, rErr := w.ReadCurrent(); rErr != nil {
						return nil, rErr
					}
				}
			} else if strings.TrimSpace(cur.APIKey) != "" {
				savedBase := strings.TrimSpace(cur.BaseURL)
				if baseURL == "" {
					baseURL = savedBase
					apiKey = strings.TrimSpace(cur.APIKey)
					reusingSaved = true
				} else {
					curNorm, curErr := normalizeBaseURLForProtocol(adapter.Meta().Protocol, savedBase)
					newNorm, newErr := normalizeBaseURLForProtocol(adapter.Meta().Protocol, baseURL)
					if newErr != nil {
						return nil, newErr
					}
					if curErr != nil || curNorm == "" || !strings.EqualFold(newNorm, curNorm) {
						return nil, &ui.UserError{
							Title: i18n.T("更换接口地址时请重新输入对应的 API Key", "Re-enter API Key when changing Base URL"),
							Cause: i18n.T("出于安全保护，修改 Base URL 指向新地址时不会自动复用原有 API Key。", "For security, the saved API Key is not reused automatically when switching to a different Base URL."),
							Fix:   []string{i18n.T("请填写新接口地址对应的 API Key 后再保存或检测。", "Enter the API Key for the new Base URL before saving or testing.")},
						}
					}
					apiKey = strings.TrimSpace(cur.APIKey)
					reusingSaved = true
				}
				if reusingSaved {
					if model == "" && strings.TrimSpace(cur.Model) != "" {
						model = strings.TrimSpace(cur.Model)
					}
					if cur.AuthMode != "" {
						authHint = string(cur.AuthMode)
					}
					if savedAllowInsecure {
						req.AllowInsecureHTTP = true
					}
				}
				if apiKey != "" && e.UI != nil {
					e.UI.RegisterSecret(apiKey)
				}
			}
		}
	}

	prep, cancelled, err := e.prepareConfigurationWithSecret(ctx, adapter, ConfigureOptions{
		Agent:             adapter.Meta().ID,
		BaseURL:           baseURL,
		Model:             model,
		Yes:               true,
		AllowInsecureHTTP: req.AllowInsecureHTTP,
	}, apiKey, authHint, dryRun)
	if err != nil || cancelled {
		return nil, err
	}
	return &PreparedDirectConfig{adapter: adapter, prep: prep}, nil
}

// TestConfigDirect performs a unified two-phase pure in-memory connectivity & live chat probe
// without writing any local configuration files or backups:
//   - Phase A: gateway reachability, API key auth, URL correction, and available models probe.
//   - Phase B: minimal live chat probe ("请只回复：你好"). If Phase A passes and Phase B fails,
//     returns (*TestConfigResult{GatewayOK: true, ChatOK: false, ...}, nil) with full Phase A data.
func (e *Engine) TestConfigDirect(ctx context.Context, req DirectConfigureOptions) (*TestConfigResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	if e.UI != nil {
		e.UI.Info(i18n.T("正在执行纯内存连通性检测（不修改本地配置文件）...", "Running in-memory connectivity test (no local config files modified)..."))
	}
	prepared, err := e.prepareConfigureDirectInternal(ctx, req, true)
	if err != nil {
		return nil, err
	}
	if prepared == nil || prepared.adapter == nil || prepared.prep == nil {
		return nil, errors.New(i18n.T("未生成有效的检测配置", "failed to prepare test configuration"))
	}

	wo := prepared.prep.writeOpts
	tempCfg := &config.CurrentConfig{
		BaseURL:  wo.BaseURL,
		APIKey:   wo.APIKey,
		Model:    wo.Model,
		AuthMode: wo.AuthMode,
	}
	if e.UI != nil {
		e.UI.RegisterSecret(tempCfg.APIKey)
	}

	rankedModels, modelCount := rankAndCapModels(prepared.adapter, prepared.prep.models, maxDiagnosticModels)

	targetOS := e.resolvedTargetOS(nil)
	proxyCfg := e.resolveProxy(ctx)
	verifyClient := e.httpClientFor(30*time.Second, proxyCfg)
	verifyDeps := e.agentRuntimeDeps(prepared.adapter, verifyClient, proxyConfigPtr(proxyCfg), targetOS, nil)

	if e.UI != nil {
		e.UI.Info(i18n.Tf(
			"即将对 %s（模型：%s）发送一次极小额真实对话检测（不修改本地配置）...",
			"Sending a minimal live chat probe to %s (model: %s, no local config modified)...",
			tempCfg.BaseURL, tempCfg.Model,
		))
	}
	stageBStart := time.Now()
	res, err := prepared.adapter.Verify(ctx, verifyDeps, tempCfg)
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
			AgentID:        prepared.adapter.Meta().ID,
			GatewayOK:      true,
			ChatOK:         false,
			BaseURL:        tempCfg.BaseURL,
			URLCorrected:   prepared.prep.urlCorrected,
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
		AgentID:      prepared.adapter.Meta().ID,
		GatewayOK:    true,
		ChatOK:       true,
		BaseURL:      tempCfg.BaseURL,
		URLCorrected: prepared.prep.urlCorrected,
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

// ConfigureDirect validates, probes, backs up, and writes agent configuration using
// the exact same internal pipeline as RunConfigure without interactive TTY prompts.
func (e *Engine) ConfigureDirect(ctx context.Context, req DirectConfigureOptions) (*config.WriteResult, error) {
	var res *config.WriteResult
	err := e.withInstanceLock(func() error {
		prepared, err := e.prepareConfigureDirectInternal(ctx, req, false)
		if err != nil {
			return err
		}
		res, err = e.commitConfiguration(prepared.adapter, prepared.prep)
		return err
	})
	return res, err
}

// RunConfigure prompts for BaseURL & API Key (no echo), enforces transport security
// policy, verifies via dual-auth / zero-billing protocol probes, supports interactive
// model selection, previews defaults, and writes merged files with immutable .bak backups.
func (e *Engine) RunConfigure(ctx context.Context, opts ConfigureOptions) error {
	return e.withInstanceLock(func() error {
		adapter, err := e.resolveTargetAgent(opts.Agent, true)
		if err != nil {
			return err
		}
		if opts.Restore {
			_, err := e.runRestoreInternal(adapter, opts)
			return err
		}
		prep, cancelled, err := e.prepareConfiguration(ctx, adapter, opts)
		if err != nil || cancelled {
			return err
		}
		_, err = e.commitConfiguration(adapter, prep)
		return err
	})
}

func normalizeBaseURLForProtocol(protocol provider.Protocol, raw string) (string, error) {
	if protocol == provider.ProtocolAnthropicMessages {
		return provider.NormalizeAnthropicBaseURL(raw)
	}
	return provider.NormalizeBaseURL(raw)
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
	tg := st.Targets[meta.ID]
	replayBaseline := !opts.Force && tg != nil && tg.ManagedInstall
	if tg != nil {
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
	if replayBaseline {
		e.ensureAgentBaselineAfterInstall(adapter, nil, nil)
	}
	e.UI.OK(i18n.Tf("%s 配置已成功还原至备份版本。", "%s configuration restored from backup.", meta.DisplayName))
	return false, nil
}

func (e *Engine) prepareConfiguration(
	ctx context.Context,
	adapter agent.Adapter,
	opts ConfigureOptions,
) (*preparedConfig, bool, error) {
	return e.prepareConfigurationWithSecret(ctx, adapter, opts, "", "", false)
}

func (e *Engine) prepareConfigurationWithSecret(
	ctx context.Context,
	adapter agent.Adapter,
	opts ConfigureOptions,
	secretOverride string,
	authHintOverride string,
	dryRun bool,
) (*preparedConfig, bool, error) {
	meta := adapter.Meta()
	targetOS := e.resolvedTargetOS(nil)

	proxyCfg := e.resolveProxy(ctx)
	probeClient := e.httpClientFor(15*time.Second, proxyCfg)
	deps := e.agentRuntimeDeps(adapter, probeClient, proxyConfigPtr(proxyCfg), targetOS, nil)

	writer, err := adapter.Config(deps)
	if err != nil {
		return nil, false, err
	}

	e.emitProxyNoticeOnce(proxyCfg)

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
		"说明：API Key 相当于你使用 AI 服务的账号密码，只会写入你本机的 %s 配置目录，绝不上传。",
		"Note: Your API Key is stored only in your local %s config directory and is never uploaded.",
		meta.DisplayName,
	))
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		e.UI.Info(i18n.T(
			"本工具默认只调用免费 /v1/messages/count_tokens 接口校验 Key（自动兼容官方与第三方中转双鉴权），不会主动产生对话费用。",
			"Validation uses the free /v1/messages/count_tokens endpoint (auto-detecting x-api-key and Bearer auth) without incurring chat charges.",
		))
	} else {
		e.UI.Info(i18n.T(
			"本工具默认只调用免费模型列表接口与零扣费 /responses 预检校验 Key，不会主动产生对话费用。",
			"Validation uses the free /models endpoint and a zero-billing /responses preflight without incurring chat charges.",
		))
	}

	rawBase := strings.TrimSpace(opts.BaseURL)
	if rawBase == "" {
		rawBase = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_BASE_URL"))
	}
	rawKey := strings.TrimSpace(secretOverride)
	if rawKey == "" {
		rawKey = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_API_KEY"))
	}
	if rawKey != "" {
		e.UI.RegisterSecret(rawKey)
	}
	requestedModel := strings.TrimSpace(opts.Model)
	authHint := strings.TrimSpace(authHintOverride)

	savedCfg, _ := e.loadReusableProfile(adapter, writer)
	savedBaseNorm := ""
	if savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" {
		if nb, nbErr := normalizeBaseURLForProtocol(meta.Protocol, savedCfg.BaseURL); nbErr == nil {
			savedBaseNorm = nb
		}
	}

	// Non-interactive empty-BaseURL reuse (symmetric with GUI): if --yes or non-TTY
	// omits --base-url and --model is updating an existing config, reuse saved BaseURL.
	if rawBase == "" && (opts.Yes || !e.UI.IsTTY()) && savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" && requestedModel != "" {
		rawBase = strings.TrimSpace(savedCfg.BaseURL)
	}

	basePrompt := i18n.T("请输入 API 接口地址（BaseURL，例如 https://api.example.com/v1）：", "Enter API Base URL (e.g. https://api.example.com/v1): ")
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		basePrompt = i18n.T("请输入 API 接口地址（BaseURL，例如 https://api.example.com）：", "Enter API Base URL (e.g. https://api.example.com): ")
	}
	if savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" {
		basePrompt = i18n.Tf("请输入 API 接口地址（直接回车沿用当前地址 %s）：", "Enter API Base URL (press Enter to keep %s): ", strings.TrimSpace(savedCfg.BaseURL))
	}

	fallbackModel, _ := adapter.SelectModel(nil)
	var (
		probeRes              *provider.ModelsResult
		apiKey                string
		notifiedPrivateBase   string
		confirmedInsecureBase string
	)

	for attempt := 1; attempt <= 3; attempt++ {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if rawBase == "" {
			if !e.UI.IsTTY() {
				if savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" {
					rawBase = strings.TrimSpace(savedCfg.BaseURL)
				} else {
					return nil, false, &ui.UserError{
						Title: i18n.T("非交互模式下缺少 API 接口地址（BaseURL）", "Missing API Base URL in non-interactive mode"),
						Cause: i18n.T("当前终端不可交互，且未提供 BaseURL 参数或已保存配置。", "Terminal is non-interactive and no Base URL was provided."),
						Fix:   []string{i18n.T("请通过 --base-url <URL> 或环境变量 AGENT_ONBOARD_BASE_URL 传入接口地址后重试。", "Pass --base-url <URL> or set AGENT_ONBOARD_BASE_URL and try again.")},
					}
				}
			} else {
				var pErr error
				rawBase, pErr = e.UI.PromptLine(basePrompt)
				if pErr != nil {
					return nil, false, pErr
				}
				if strings.TrimSpace(rawBase) == "" && savedCfg != nil && strings.TrimSpace(savedCfg.BaseURL) != "" {
					rawBase = strings.TrimSpace(savedCfg.BaseURL)
				}
			}
		}

		normBase, bErr := normalizeBaseURLForProtocol(meta.Protocol, rawBase)
		if bErr != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			if dryRun || !e.UI.IsTTY() || attempt == 3 {
				return nil, false, bErr
			}
			ui.RenderError(e.UI.Err, bErr, e.UI.Secrets()...)
			e.UI.Warn(i18n.T("请核对接口地址后重新输入（按 Ctrl+C 可随时退出）。", "Check the Base URL and try again (Ctrl+C to exit)."))
			rawBase = ""
			continue
		}

		switch provider.ClassifyBaseURLTransport(normBase) {
		case provider.TransportHTTPS, provider.TransportLoopbackHTTP:
		case provider.TransportPrivateHTTP:
			if notifiedPrivateBase != normBase {
				notifiedPrivateBase = normBase
				e.UI.Info(i18n.Tf(
					"[提示] 当前接口地址（%s）使用局域网/内网明文 HTTP（未加密），请确认处于可信内网环境。",
					"[Note] Endpoint %s uses unencrypted LAN/private HTTP; make sure you trust this network.",
					normBase,
				))
			}
		case provider.TransportPublicPlaintextHTTP:
			if !opts.AllowInsecureHTTP {
				if opts.Yes || !e.UI.IsTTY() {
					return nil, false, &ui.UserError{
						Code:  "insecure_http_required",
						Title: i18n.T("安全红线：已拒绝通过公网明文 HTTP 传输 API Key", "Security Block: Refused plaintext HTTP over public network"),
						Cause: i18n.Tf("接口地址 %q 使用未加密的公网 http:// 协议，直接请求会导致 API Key 在公网明文暴露。", "Endpoint %q uses unencrypted public http://, which would expose your API Key in plaintext.", normBase),
						Fix: []string{
							i18n.T("请将接口地址改为 https:// 加密地址（推荐）。", "Switch the Base URL to https:// (recommended)."),
							i18n.T("若确需在受控测试环境连接公网明文 HTTP 接口，请在图形界面弹窗确认或移除 --yes 在交互终端中手动确认。", "If plaintext HTTP is strictly required in a controlled test environment, enable the plaintext HTTP option in Advanced settings or confirm interactively."),
						},
					}
				}
				if confirmedInsecureBase != normBase {
					e.UI.Warn(i18n.Tf("安全警告：接口地址 %s 使用未加密的公网明文 HTTP，继续将导致 API Key 在公网明文传输！", "Security warning: %s uses unencrypted public HTTP; your API Key will be sent in plaintext!", normBase))
					ok, cErr := e.UI.Confirm(i18n.T("仍要继续向该公网明文 HTTP 地址发送 API Key 吗？(y/N): ", "Continue sending your API Key over public plaintext HTTP? (y/N): "))
					if cErr != nil {
						return nil, false, cErr
					}
					if !ok {
						e.UI.Info(i18n.T("已取消公网明文 HTTP 连接，未发送 API Key。", "Canceled public plaintext HTTP connection; API Key was not sent."))
						return nil, true, nil
					}
					confirmedInsecureBase = normBase
				}
			}
		}

		if rawKey == "" {
			canReuseSaved := savedCfg != nil && strings.TrimSpace(savedCfg.APIKey) != ""
			sameAsSavedBase := canReuseSaved && savedBaseNorm != "" && strings.EqualFold(savedBaseNorm, normBase)
			if sameAsSavedBase && (opts.Yes || !e.UI.IsTTY()) {
				rawKey = strings.TrimSpace(savedCfg.APIKey)
				e.UI.RegisterSecret(rawKey)
				if authHint == "" && savedCfg.AuthMode != "" {
					authHint = string(savedCfg.AuthMode)
				}
				e.UI.Info(i18n.T("未提供新 API Key，已沿用本机已保存的密钥（接口地址未变化）。", "No new API Key provided; reusing saved key for unchanged Base URL."))
			} else if canReuseSaved && !sameAsSavedBase && (opts.Yes || !e.UI.IsTTY()) {
				return nil, false, &ui.UserError{
					Title: i18n.T("已更换接口地址，请重新输入 API Key", "Base URL changed; please enter API Key"),
					Cause: i18n.T("为防止本机旧密钥被自动发送到新的接口地址，更换 BaseURL 时禁止留空复用旧密钥。", "To prevent leaking an existing key to a new endpoint, reusing a saved key across different Base URLs is disallowed."),
					Fix:   []string{i18n.T("请通过环境变量 AGENT_ONBOARD_API_KEY 传入新接口地址对应的 API Key 后重试。", "Provide the API Key for the new Base URL (or via AGENT_ONBOARD_API_KEY) and retry.")},
				}
			} else if !e.UI.IsTTY() {
				return nil, false, &ui.UserError{
					Title: i18n.T("非交互模式下缺少 API Key", "Missing API Key in non-interactive mode"),
					Cause: i18n.T("当前终端不可交互，且未检测到环境变量 AGENT_ONBOARD_API_KEY。", "Terminal is non-interactive and AGENT_ONBOARD_API_KEY is not set."),
					Fix:   []string{i18n.T("请设置环境变量 AGENT_ONBOARD_API_KEY 后重试，或在交互终端中运行。", "Set AGENT_ONBOARD_API_KEY and retry, or run in an interactive terminal.")},
				}
			} else {
				keyPrompt := i18n.T("请粘贴你的 API Key（输入时已关闭回显，回车确认）：", "Paste your API Key (input hidden, press Enter): ")
				if sameAsSavedBase {
					keyPrompt = i18n.T("请粘贴你的 API Key（直接回车沿用本机已保存的密钥）：", "Paste your API Key (press Enter to keep saved key): ")
				}
				var pErr error
				rawKey, pErr = e.UI.PromptSecret(keyPrompt)
				if pErr != nil {
					return nil, false, pErr
				}
				if strings.TrimSpace(rawKey) == "" && canReuseSaved {
					if sameAsSavedBase {
						rawKey = strings.TrimSpace(savedCfg.APIKey)
						e.UI.RegisterSecret(rawKey)
						if authHint == "" && savedCfg.AuthMode != "" {
							authHint = string(savedCfg.AuthMode)
						}
						e.UI.Info(i18n.T("未输入新 API Key，已沿用本机已保存的密钥（接口地址未变化）。", "No new API Key entered; reusing saved key for unchanged Base URL."))
					} else {
						reuseErr := &ui.UserError{
							Title: i18n.T("已更换接口地址，请重新输入 API Key", "Base URL changed; please enter API Key"),
							Cause: i18n.T("为防止本机旧密钥被自动发送到新的接口地址，更换 BaseURL 时禁止留空复用旧密钥。", "To prevent leaking an existing key to a new endpoint, reusing a saved key across different Base URLs is disallowed."),
							Fix:   []string{i18n.T("请输入新接口地址对应的 API Key 后重试。", "Enter the API Key for the new Base URL and retry.")},
						}
						if dryRun || !e.UI.IsTTY() || attempt == 3 {
							return nil, false, reuseErr
						}
						ui.RenderError(e.UI.Err, reuseErr, e.UI.Secrets()...)
						continue
					}
				}
			}
		}

		normKey, kErr := provider.NormalizeKey(rawKey)
		if kErr != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			if dryRun || !e.UI.IsTTY() || attempt == 3 {
				return nil, false, kErr
			}
			ui.RenderError(e.UI.Err, kErr, e.UI.Secrets()...)
			rawKey = ""
			continue
		}
		e.UI.RegisterSecret(normKey)
		apiKey = normKey

		if meta.Protocol == provider.ProtocolAnthropicMessages {
			e.UI.Info(i18n.T("正在通过免费 /v1/messages/count_tokens 接口验证 API Key...", "Validating API Key via free /v1/messages/count_tokens endpoint..."))
		} else {
			e.UI.Info(i18n.T("正在通过免费 /models 接口验证 API Key 并自动挑选默认模型...", "Validating API Key via free /models endpoint and selecting a default model..."))
		}

		res, pErr := provider.ProbeModelsWithOptions(ctx, probeClient, provider.ProbeModelsOptions{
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
			if ctx.Err() != nil || errors.Is(pErr, context.Canceled) {
				return nil, false, pErr
			}
			var unsupportedErr *provider.UnsupportedModelError
			if !dryRun && errors.As(pErr, &unsupportedErr) && e.UI.IsTTY() && !opts.Yes && attempt < 3 {
				e.UI.Warn(i18n.Tf("接口连接与 API Key 均已连通，但该服务商不支持模型 %q。", "Endpoint & API Key OK, but this provider does not support model %q.", unsupportedErr.RejectedModel))
				customModel, mErr := e.promptCustomModelID(unsupportedErr.Models, meta.Protocol)
				if mErr != nil {
					return nil, false, mErr
				}
				if customModel != "" {
					requestedModel = customModel
					authHint = unsupportedErr.AuthMode
					continue
				}
			}
			if dryRun || !e.UI.IsTTY() || attempt == 3 {
				return nil, false, pErr
			}
			ui.RenderError(e.UI.Err, pErr, e.UI.Secrets()...)
			e.UI.Warn(i18n.T("请核对地址或 Key 后重新输入（按 Ctrl+C 可随时退出）。", "Check the Base URL or API Key and try again (Ctrl+C to exit)."))
			rawBase = ""
			rawKey = ""
			authHint = ""
			continue
		}
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		probeRes = res
		break
	}

	selectedModel := requestedModel
	if selectedModel == "" {
		selectedModel = probeRes.SelectedModel
	}

	verifyCmd := "agent-onboard verify"
	if def := e.registry().Default(); def != nil && meta.ID != def.Meta().ID {
		verifyCmd = "agent-onboard verify --agent " + meta.ID
	}

	if probeRes.URLCorrected && !dryRun {
		e.UI.OK(i18n.T("已自动补全规范接口地址：", "Normalized Base URL: ") + probeRes.ResolvedBaseURL)
	}
	if probeRes.QuotaLikely && !dryRun {
		e.UI.Warn(i18n.T("检测到该账号可能存在余额不足或额度耗尽（配置已允许保存，请充值后运行验活）。", "Account balance/quota may be exhausted (config can still be saved; top up before running live verification)."))
	}

	if meta.Protocol == provider.ProtocolAnthropicMessages {
		authLabel := "x-api-key"
		if probeRes.AuthMode == provider.AuthModeBearer {
			authLabel = i18n.T("Bearer Token（中转兼容模式）", "Bearer Token (Relay compatibility mode)")
		}
		if probeRes.ModelsEndpointAvailable {
			e.UI.OK(i18n.Tf("Key 验证通过（免费 /v1/messages/count_tokens 校验，鉴权方式：%s），推荐模型：%s（后续随时可改）。", "Key verified via /v1/messages/count_tokens (auth: %s); recommended model: %s.", authLabel, selectedModel))
		} else {
			e.UI.Warn(i18n.Tf("该接口未开放 /v1/messages/count_tokens（404/405），暂选默认模型 %s；配置完成后可运行 %s 实测。", "/v1/messages/count_tokens unavailable (404/405); using default model %s. Run `%s` to verify.", selectedModel, verifyCmd))
		}
	} else if probeRes.ModelsEndpointAvailable {
		e.UI.OK(i18n.Tf("Key 与 /responses 协议预检通过（共检测到 %d 个可用模型），已自动为你推荐默认模型：%s（后续随时可改）。", "Key & /responses preflight passed (%d models found); recommended model: %s.", len(probeRes.Models), selectedModel))
	} else {
		e.UI.Warn(i18n.Tf("该接口未开放 /models 列表（404），/responses 预检已通过，暂选默认模型 %s；配置完成后可运行 %s 实测。", "/models unavailable (404), /responses preflight passed; using default model %s. Run `%s` to verify.", selectedModel, verifyCmd))
	}

	// Interactive model picker when --model was not explicitly pinned on CLI.
	if strings.TrimSpace(opts.Model) == "" && requestedModel == "" && e.UI.IsTTY() && !opts.Yes {
		picked, pickErr := e.promptInteractiveModelChoice(probeRes.Models, selectedModel, meta.Protocol)
		if pickErr != nil {
			return nil, false, pickErr
		}
		if picked != "" {
			selectedModel = picked
		}
	}

	if !dryRun {
		previews, pErr := writer.PreviewDefaults(targetOS)
		if pErr != nil {
			return nil, false, pErr
		}

		e.UI.Printf(i18n.T("\n即将写入以下 %s 配置（写前自动备份原配置）：\n", "\nWriting %s configuration (existing files backed up automatically):\n"), meta.DisplayName)
		e.UI.Printf(i18n.T("  • 目标文件：%s\n", "  • Target files: %s\n"), strings.Join(writer.TargetPaths(), ", "))
		e.UI.Printf(i18n.T("  • 接口地址：%s\n", "  • Base URL: %s\n"), probeRes.ResolvedBaseURL)
		e.UI.Printf(i18n.T("  • API Key ：%s\n", "  • API Key: %s\n"), ui.MaskSecret(apiKey))
		if meta.Protocol == provider.ProtocolAnthropicMessages {
			if probeRes.AuthMode == provider.AuthModeBearer {
				e.UI.Println(i18n.T("  • 鉴权方式：ANTHROPIC_AUTH_TOKEN（Bearer 中转兼容）", "  • Auth mode: ANTHROPIC_AUTH_TOKEN (Bearer)"))
			} else {
				e.UI.Println(i18n.T("  • 鉴权方式：ANTHROPIC_API_KEY（x-api-key 标准模式）", "  • Auth mode: ANTHROPIC_API_KEY (x-api-key)"))
			}
		}
		e.UI.Printf(i18n.T("  • 默认模型：%s\n", "  • Default model: %s\n"), selectedModel)
		for _, p := range previews {
			if label := strings.TrimSpace(p.Label); label != "" {
				e.UI.Printf(i18n.T("  • 开箱优化：%s\n", "  • Default preset: %s\n"), label)
			}
		}

		if !opts.Yes {
			ok, cErr := e.UI.Confirm(i18n.T("\n确认写入配置？输入 y 继续，其他键取消：", "\nWrite configuration? Enter y to continue, anything else to cancel: "))
			if cErr != nil {
				return nil, false, cErr
			}
			if !ok {
				e.UI.Info(i18n.T("已取消写入，未对本机配置做任何修改。", "Canceled; no local config files were modified."))
				return nil, true, nil
			}
		}
	}

	return &preparedConfig{
		deps:              deps,
		writer:            writer,
		urlCorrected:      probeRes.URLCorrected,
		allowInsecureHTTP: opts.AllowInsecureHTTP || strings.HasPrefix(strings.ToLower(probeRes.ResolvedBaseURL), "http://"),
		models:            probeRes.Models,
		writeOpts: config.WriteOptions{
			BaseURL:     probeRes.ResolvedBaseURL,
			APIKey:      apiKey,
			Model:       selectedModel,
			TargetOS:    targetOS,
			AuthMode:    config.AuthMode(probeRes.AuthMode),
			GitBashPath: e.managedGitBashForWrite(targetOS, meta.ID == catalog.ComponentClaudeCLI),
		},
	}, false, nil
}

func (e *Engine) commitConfiguration(adapter agent.Adapter, prep *preparedConfig) (*config.WriteResult, error) {
	meta := adapter.Meta()
	writeOpts := prep.writeOpts
	if writeOpts.GitBashPath == "" {
		writeOpts.GitBashPath = e.managedGitBashForWrite(writeOpts.TargetOS, meta.ID == catalog.ComponentClaudeCLI)
	}
	writeRes, err := prep.writer.Write(writeOpts)
	if err != nil {
		return nil, err
	}
	_ = profile.Save(e.AppHome, profile.SavedProfile{
		AgentID:           authScopeForAdapter(adapter),
		BaseURL:           writeOpts.BaseURL,
		APIKey:            writeOpts.APIKey,
		Model:             writeOpts.Model,
		AuthMode:          writeOpts.AuthMode,
		AllowInsecureHTTP: prep.allowInsecureHTTP || strings.HasPrefix(strings.ToLower(writeOpts.BaseURL), "http://"),
	})
	writeRes.BaseURL = writeOpts.BaseURL
	writeRes.URLCorrected = prep.urlCorrected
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
	if cfgHome, hErr := adapter.ConfigHome(prep.deps); hErr == nil && cfgHome != "" {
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

	e.UI.OK(i18n.T("配置写入完成！备份保存在：", "Configuration saved! Backup stored at: ") + writeRes.BackupDir)
	return writeRes, nil
}

func (e *Engine) promptCustomModelID(discovered []string, proto provider.Protocol) (string, error) {
	examples := "deepseek-chat / glm-4.7 / kimi-k2 / claude-sonnet-4-5"
	if proto == provider.ProtocolOpenAIResponses {
		examples = "gpt-5.4-codex / gpt-4o / o3"
	}
	if len(discovered) > 0 {
		limit := min(5, len(discovered))
		examples = strings.Join(discovered[:limit], " / ")
	}
	line, err := e.UI.PromptLine(i18n.Tf("请输入你的服务商支持的模型 ID（例如 %s）：", "Enter a model ID supported by your provider (e.g. %s): ", examples))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func (e *Engine) promptInteractiveModelChoice(models []string, recommended string, proto provider.Protocol) (string, error) {
	var choices []string
	if recommended != "" {
		choices = append(choices, recommended)
	}
	for _, m := range models {
		m = strings.TrimSpace(m)
		if m != "" && !slices.Contains(choices, m) {
			choices = append(choices, m)
			if len(choices) >= 5 {
				break
			}
		}
	}

	defaultModel := recommended
	if len(choices) > 0 {
		defaultModel = choices[0]
	}

	prompt := i18n.Tf("模型确认：直接按回车使用 %s，或输入 M 手动填写自定义模型 ID：", "Confirm model: press Enter for %s, or enter M for a custom model ID: ", defaultModel)
	warnMsg := i18n.T("无效输入：请直接按回车采用推荐模型，或输入 M 手动填写模型 ID。", "Invalid input: press Enter for the recommended model, or enter M for a custom model ID.")
	if len(choices) > 1 {
		e.UI.Println(i18n.T("\n请选择默认使用的模型（直接按回车采用第 1 项推荐模型）：", "\nSelect default model (press Enter for #1 recommended):"))
		for i, m := range choices {
			if i == 0 {
				e.UI.Printf(i18n.T("  [%d] %s（推荐）\n", "  [%d] %s (Recommended)\n"), i+1, m)
			} else {
				e.UI.Printf("  [%d] %s\n", i+1, m)
			}
		}
		e.UI.Println(i18n.T("  [M] 手动输入其他模型 ID（如 deepseek-chat / glm-4.7 / kimi-k2）", "  [M] Enter another model ID manually (e.g. deepseek-chat / glm-4.7 / kimi-k2)"))
		prompt = i18n.Tf("请输入编号 1-%d、输入 M 手填，或直接回车（默认 1）：", "Enter 1-%d, M for custom, or press Enter (default 1): ", len(choices))
		warnMsg = i18n.Tf("无效输入：请输入 1-%d 之间的编号、直接回车采用推荐模型，或输入 M 手填模型 ID。", "Invalid input: enter 1-%d, press Enter for recommended, or enter M for custom.", len(choices))
	}

	for tries := 0; tries < 3; tries++ {
		raw, err := e.UI.PromptLine(prompt)
		if err != nil {
			return "", err
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "1" {
			return defaultModel, nil
		}
		if strings.EqualFold(trimmed, "m") {
			custom, cErr := e.promptCustomModelID(models, proto)
			if cErr != nil || custom == "" {
				return defaultModel, cErr
			}
			return custom, nil
		}
		if len(choices) > 1 {
			if idx, convErr := strconv.Atoi(trimmed); convErr == nil {
				if idx >= 1 && idx <= len(choices) {
					return choices[idx-1], nil
				}
				e.UI.Warn(i18n.Tf("编号超出范围，请输入 1-%d 之间的数字、输入 M 手填，或直接回车。", "Out of range; enter 1-%d, M for custom, or press Enter.", len(choices)))
				continue
			}
		}
		if slices.Contains(models, trimmed) || looksLikeModelID(trimmed) {
			return trimmed, nil
		}
		e.UI.Warn(warnMsg)
	}
	return defaultModel, nil
}

func looksLikeModelID(s string) bool {
	if len(s) < 3 || strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	switch strings.ToLower(s) {
	case "y", "n", "yes", "no", "true", "false", "quit", "exit":
		return false
	}
	hasAlpha := false
	hasSepOrDigit := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasAlpha = true
		}
		if (r >= '0' && r <= '9') || r == '-' || r == '.' || r == '_' || r == '/' || r == ':' {
			hasSepOrDigit = true
		}
	}
	return hasAlpha && hasSepOrDigit
}

func (e *Engine) managedGitBashForWrite(targetOS string, needsGitBash bool) string {
	if !needsGitBash || !strings.EqualFold(targetOS, "windows") {
		return ""
	}
	if p := install.GitBashPath(e.AppHome); p != "" {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}
